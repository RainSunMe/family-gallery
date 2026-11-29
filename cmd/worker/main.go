// Command worker is the optional analysis worker described in
// docs/11-ai-analysis.md.
//
// It is a separate process, normally a separate machine: it reads previews
// straight from the bucket, computes burst grouping, a no-reference quality
// score and (through a separate face provider) face embeddings, and writes the
// small results back through the token-authenticated integration API.
//
// Everything it remembers lives in one JSON file inside CACHE_DIR. That file is
// a cache: delete it and the worker rebuilds from the main server, which holds
// the only facts that matter (people, names, merges, chosen frames). The worker
// never invents an id and never writes a row the server forbids.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/RainSunMe/family-gallery/internal/analysis"
	_ "golang.org/x/image/webp"
)

type config struct {
	GalleryURL      string
	Token           string
	Owner           string
	CacheDir        string
	Interval        time.Duration
	Batch           int
	AnalyzerVersion string
	FaceProviderURL string
	// SignVia selects which bucket endpoint the server signs for. A worker
	// inside the private network asks for "internal": SigV4 covers the Host
	// header, so a URL signed for the public host cannot simply be rewritten.
	SignVia string
}

func loadConfig(once bool) (config, error) {
	get := func(key, fallback string) string {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
		return fallback
	}
	cfg := config{
		GalleryURL:      strings.TrimRight(get("GALLERY_URL", "http://127.0.0.1:8080"), "/"),
		Token:           get("INTEGRATION_TOKEN", ""),
		Owner:           get("WORKER_OWNER", hostname()),
		CacheDir:        get("WORKER_CACHE_DIR", "./worker-cache"),
		Interval:        duration(get("WORKER_POLL_INTERVAL", "45s"), 45*time.Second),
		Batch:           integer(get("WORKER_BATCH", "40"), 40),
		AnalyzerVersion: get("WORKER_ANALYZER_VERSION", "burst-quality-v3"),
		FaceProviderURL: get("FACE_PROVIDER_URL", ""),
		SignVia:         get("WORKER_SIGN_VIA", "public"),
	}
	if cfg.Token == "" {
		return cfg, errors.New("INTEGRATION_TOKEN must be set")
	}
	_ = once
	return cfg, nil
}

func hostname() string {
	if value, err := os.Hostname(); err == nil && value != "" {
		return value
	}
	return "worker"
}

func duration(raw string, fallback time.Duration) time.Duration {
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func integer(raw string, fallback int) int {
	value := 0
	if _, err := fmt.Sscanf(raw, "%d", &value); err != nil || value <= 0 {
		return fallback
	}
	return value
}

func main() {
	once := flag.Bool("once", false, "run a single cycle and exit (used for cron and for idempotency checks)")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := loadConfig(*once)
	if err != nil {
		logger.Error("configuration error", "error", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(cfg.CacheDir, 0o755); err != nil {
		logger.Error("cache directory", "error", err)
		os.Exit(1)
	}
	client := &client{base: cfg.GalleryURL, token: cfg.Token, http: &http.Client{Timeout: 60 * time.Second}}
	state := loadState(cfg.CacheDir)
	worker := &runner{cfg: cfg, client: client, state: state, log: logger,
		dirty: map[string]bool{}, links: map[string][]linkedPerson{}, faceCounts: map[string]int{}}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		if err := worker.cycle(ctx); err != nil {
			logger.Warn("cycle failed", "error", err)
		}
		if *once {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cfg.Interval):
		}
	}
}

// ---- integration client ----

type client struct {
	base  string
	token string
	http  *http.Client
}

func (c *client) do(ctx context.Context, method, path string, input, output any) error {
	var body *bytes.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	} else {
		body = bytes.NewReader(nil)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		var failure struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(response.Body).Decode(&failure)
		return fmt.Errorf("%s %s: %d %s %s", method, path, response.StatusCode, failure.Error.Code, failure.Error.Message)
	}
	if output == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(response.Body).Decode(output)
}

type apiPhoto struct {
	ID              string `json:"id"`
	AlbumID         string `json:"album_id"`
	Name            string `json:"name"`
	Mime            string `json:"mime"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	TakenAt         string `json:"taken_at"`
	CreatedAt       string `json:"created_at"`
	DeletedAt       string `json:"deleted_at"`
	AnalyzerVersion string `json:"analyzer_version"`
}

type apiPerson struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	MergedInto string `json:"merged_into"`
	DeletedAt  string `json:"deleted_at"`
	PhotoCount int    `json:"photo_count"`
	Suspect    bool   `json:"suspect"`
	// CentroidEpoch changes when a human edits this person's links. The local
	// centroid is a running average and cannot have a face subtracted from it, so
	// a changed epoch is the only signal that it has to be thrown away and
	// recomputed.
	CentroidEpoch int `json:"centroid_epoch"`
	// SuspectBy says who decided the bystander flag. 'user' is final: the worker
	// must not second-guess it, in either direction.
	SuspectBy string `json:"suspect_by"`
	UpdatedAt string `json:"updated_at"`
}

type apiLink struct {
	PhotoID   string  `json:"photo_id"`
	PersonID  string  `json:"person_id"`
	Origin    string  `json:"origin"`
	State     string  `json:"state"`
	Score     float64 `json:"score"`
	BBox      string  `json:"bbox"`
	Locked    bool    `json:"locked"`
	UpdatedAt string  `json:"updated_at"`
}

// ---- persisted state ----

type state struct {
	Cursor string `json:"cursor"`
	// CursorVersion is the analyzer that drew that cursor. A cursor is only
	// meaningful for the version that produced it: after an upgrade the
	// photographs behind it have never been measured by the new analyzer, and a
	// run that resumed from it would silently skip the whole library and report
	// nothing, with no error to show that nothing happened.
	CursorVersion string                       `json:"cursor_version"`
	Frames        map[string]analysis.Frame    `json:"frames"`
	Versions      map[string]string            `json:"versions"`
	Centroids     map[string]analysis.Centroid `json:"centroids"`
	Groups        map[string][]string          `json:"groups"`
	// Rejected remembers pairs a human said no to, so a rebuild does not ask the
	// same question again.
	Rejected map[string]bool `json:"rejected"`
	// Locked mirrors the server's locked rows: never overwrite, never re-ask.
	Locked map[string]bool `json:"locked"`
	// Epochs records which version of a person's links each centroid was built
	// from. A mismatch means the average is stale and the person's photographs
	// have to be measured again.
	Epochs map[string]int `json:"epochs"`
}

func loadState(dir string) *state {
	out := &state{
		Frames:    map[string]analysis.Frame{},
		Versions:  map[string]string{},
		Centroids: map[string]analysis.Centroid{},
		Groups:    map[string][]string{},
		Rejected:  map[string]bool{},
		Locked:    map[string]bool{},
		Epochs:    map[string]int{},
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, out)
	if out.Frames == nil {
		out.Frames = map[string]analysis.Frame{}
	}
	if out.Versions == nil {
		out.Versions = map[string]string{}
	}
	if out.Centroids == nil {
		out.Centroids = map[string]analysis.Centroid{}
	}
	if out.Epochs == nil {
		out.Epochs = map[string]int{}
	}
	if out.Groups == nil {
		out.Groups = map[string][]string{}
	}
	if out.Rejected == nil {
		out.Rejected = map[string]bool{}
	}
	if out.Locked == nil {
		out.Locked = map[string]bool{}
	}
	return out
}

func (s *state) save(dir string) error {
	encoded, err := json.Marshal(s)
	if err != nil {
		return err
	}
	target := filepath.Join(dir, "state.json")
	temporary := target + ".tmp"
	if err := os.WriteFile(temporary, encoded, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, target)
}

// ---- runner ----

type runner struct {
	cfg    config
	client *client
	state  *state
	log    *slog.Logger

	// Per-cycle scratch. dirty holds the photos whose measurements changed and
	// must be reported; links seeds centroids from the server's own rows so a
	// fresh worker reuses existing people instead of inventing duplicates.
	dirty      map[string]bool
	links      map[string][]linkedPerson
	faces      []peopleEntry
	faceCounts map[string]int
}

func (r *runner) cycle(ctx context.Context) error {
	// Without the lease this cycle can only read. Doing the analysis anyway
	// would be worse than useless: `analyse` records each photo's
	// analyzer_version in the local state, so a cycle that measured a batch and
	// then had its results rejected would mark those photos done and never
	// report them again. Two workers also must not write the same projection,
	// or names and scores flip back and forth on every poll.
	if !r.acquireLease(ctx) {
		r.log.Info("lease held by another worker, idling this cycle")
		return nil
	}

	people, err := r.syncPeople(ctx)
	if err != nil {
		return fmt.Errorf("sync people: %w", err)
	}

	photos, err := r.fetchCatalog(ctx)
	if err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	pending := r.pending(photos)
	if len(pending) > 0 {
		r.log.Info("analysing", "photos", len(pending))
		// The lease has a short TTL so a dead worker loses it quickly, which
		// means a long batch must keep renewing. Without this the settings page
		// reported "no analysis node" for the whole of a first run: the worker
		// was working hard while its lease had already been written off.
		if err := r.analyseWithLease(ctx, pending); err != nil {
			return fmt.Errorf("analyse: %w", err)
		}
	}

	// Submit whatever is left over, then recompute groups from the complete
	// picture. Per-batch submission during `analyse` keeps the server's progress
	// moving and bounds the loss when a cycle is interrupted.
	if err := r.flush(ctx, photos); err != nil {
		return err
	}
	bursts := r.bursts()
	// The bystander verdict depends on the names and on the centroids, so it is
	// recomputed here and sent alongside the groups. It is also the only part of
	// this cycle that can produce work with no photograph pending: naming a person
	// changes the verdict for bystanders that were already measured.
	strangers := r.strangers(people)
	if len(bursts) > 0 || len(strangers) > 0 {
		if err := r.post(ctx, resultsPayload{
			Version: r.cfg.AnalyzerVersion, Owner: r.cfg.Owner,
			Bursts: bursts, Strangers: strangers,
		}); err != nil {
			return err
		}
	}
	if err := r.state.save(r.cfg.CacheDir); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

// post sends one payload and clears the cycle scratch only on success, so a
// failed call is retried on the next round instead of being forgotten.
func (r *runner) post(ctx context.Context, payload resultsPayload) error {
	var response struct {
		Applied map[string]int `json:"applied"`
	}
	if err := r.client.do(ctx, http.MethodPost, "/api/v1/integrations/results", payload, &response); err != nil {
		return fmt.Errorf("post results: %w", err)
	}
	r.log.Info("results posted",
		"analysis", response.Applied["analysis"],
		"bursts", response.Applied["bursts"],
		"people", response.Applied["people"])
	// Only the entries that were just accepted are cleared; a partial batch
	// leaves the rest queued for the next flush.
	sent := make(map[string]bool, len(payload.Analysis))
	for _, item := range payload.Analysis {
		sent[item.PhotoID] = true
	}
	for id := range sent {
		delete(r.dirty, id)
		delete(r.faceCounts, id)
	}
	if len(payload.People) > 0 {
		r.faces = nil
	}
	return nil
}

// flush submits the measurements and face attributions collected so far.
func (r *runner) flush(ctx context.Context, photos []apiPhoto) error {
	analysis := r.analysisEntries(photos)
	people := dedupeFaces(r.faces)
	if len(analysis) == 0 && len(people) == 0 {
		return nil
	}
	err := r.post(ctx, resultsPayload{
		Version: r.cfg.AnalyzerVersion, Owner: r.cfg.Owner,
		Analysis: analysis, People: people,
	})
	if err != nil {
		// Keep the faces so the next flush retries them. Losing them would leave
		// those photos with no row at all until a full re-analysis.
		return err
	}
	// Each entry has been delivered; holding it would re-send the whole library on
	// every later batch.
	r.faces = nil
	return nil
}

// dedupeFaces keeps the strongest claim per (photo, person). A face can be
// assigned to the same person twice in one photo, and the server would accept
// both; removing them here keeps a first-run payload small.
//
// "Strongest" means the best cover, not the highest match score: once the
// duplicate is gone the surviving row is also what the roster may show as the
// person's portrait, and a confident match on a bad photograph is exactly the
// thing the cover ranking exists to avoid.
func dedupeFaces(entries []peopleEntry) []peopleEntry {
	if len(entries) == 0 {
		return nil
	}
	best := make(map[string]peopleEntry, len(entries))
	order := make([]string, 0, len(entries))
	for _, entry := range entries {
		key := entry.PhotoID + "|" + entry.PersonID
		if existing, ok := best[key]; ok {
			if entry.CoverScore > existing.CoverScore ||
				(entry.CoverScore == existing.CoverScore && entry.Score > existing.Score) {
				best[key] = entry
			}
			continue
		}
		best[key] = entry
		order = append(order, key)
	}
	out := make([]peopleEntry, 0, len(order))
	for _, key := range order {
		out = append(out, best[key])
	}
	return out
}

func (r *runner) acquireLease(ctx context.Context) bool {
	var response struct {
		Granted bool `json:"granted"`
	}
	err := r.client.do(ctx, http.MethodPost, "/api/v1/integrations/lease",
		map[string]any{"owner": r.cfg.Owner, "ttl_seconds": int((2 * r.cfg.Interval).Seconds()) + 30}, &response)
	return err == nil && response.Granted
}

// syncPeople mirrors the roster locally. Full list, not incremental: a household
// has tens of people, and a full list cannot miss a rename. The list is returned
// because the bystander verdict is computed from it.
func (r *runner) syncPeople(ctx context.Context) ([]apiPerson, error) {
	var people struct {
		Items []apiPerson `json:"items"`
	}
	if err := r.client.do(ctx, http.MethodGet, "/api/v1/integrations/people", nil, &people); err != nil {
		return nil, err
	}
	visible := map[string]bool{}
	// A name is the user saying "this person exists". Their unconfirmed rows are
	// then worth rebuilding a centroid from; an unnamed cluster is still the
	// machine's own guess, and seeding from it would re-import whatever that guess
	// got wrong.
	named := map[string]bool{}
	for _, person := range people.Items {
		if person.DeletedAt != "" || person.MergedInto != "" {
			delete(r.state.Centroids, person.ID)
			continue
		}
		visible[person.ID] = true
		if strings.TrimSpace(person.Label) != "" {
			named[person.ID] = true
		}
	}
	for id := range r.state.Centroids {
		if !visible[id] {
			delete(r.state.Centroids, id)
		}
	}
	// Pull links so a fresh worker can rebuild centroids from the server's own
	// rows, including confirmations and rejections a human made.
	// Every link is kept, not only the ones that seed a centroid: recomputing a
	// person's average needs the list of photographs still filed under them.
	allLinks := make([]apiLink, 0, 256)
	cursor := ""
	for page := 0; page < 200; page++ {
		var links struct {
			Items      []apiLink `json:"items"`
			NextCursor string    `json:"next_cursor"`
		}
		path := "/api/v1/integrations/photo-people"
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		if err := r.client.do(ctx, http.MethodGet, path, nil, &links); err != nil {
			return nil, err
		}
		for _, link := range links.Items {
			allLinks = append(allLinks, link)
			key := link.PhotoID + "|" + link.PersonID
			if link.State == "rejected" {
				r.state.Rejected[key] = true
				continue
			}
			if link.Locked {
				r.state.Locked[key] = true
			}
			// Seeding rules, in order of what the server can vouch for:
			//   confirmed / locked — a person's explicit assertion, always used;
			//   suggested on a *named* person — the user accepted that this
			//     person exists, so their unconfirmed rows are the best material
			//     available for a rebuild, and refusing them would make a named
			//     person lose their centroid entirely;
			//   suggested on an unnamed person — the machine's own guess, which a
			//     rebuild must not inherit.
			if link.State == "confirmed" || link.Locked || named[link.PersonID] {
				r.links[link.PhotoID] = append(r.links[link.PhotoID],
					linkedPerson{PersonID: link.PersonID, BBox: link.BBox, Score: link.Score})
			}
		}
		if links.NextCursor == "" {
			break
		}
		cursor = links.NextCursor
	}
	// A human correction invalidates the affected averages. Doing this after the
	// links are in hand means the photographs to re-measure are known.
	r.refreshCentroids(people.Items, linksByPerson(allLinks))
	return people.Items, nil
}

// fetchCatalog walks the created_at cursor. The cursor is only trusted after a
// complete run by the same analyzer: if the local state was wiped or the analyzer
// changed, everything is re-read, because grouping needs the whole album and a
// new analyzer has to see every photograph at least once.
func (r *runner) fetchCatalog(ctx context.Context) ([]apiPhoto, error) {
	cursor := catalogStart(r.state.Cursor, r.state.CursorVersion, r.cfg.AnalyzerVersion, len(r.state.Frames))
	collected := make([]apiPhoto, 0, 256)
	for page := 0; page < 2000; page++ {
		path := fmt.Sprintf("/api/v1/integrations/photos?limit=%d", r.cfg.Batch*5)
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		var result struct {
			Items      []apiPhoto `json:"items"`
			NextCursor string     `json:"next_cursor"`
		}
		if err := r.client.do(ctx, http.MethodGet, path, nil, &result); err != nil {
			return nil, err
		}
		collected = append(collected, result.Items...)
		if result.NextCursor == "" {
			// The walk reached the end, so this cursor is now the whole library as
			// far as this analyzer is concerned.
			r.state.Cursor = cursor
			r.state.CursorVersion = r.cfg.AnalyzerVersion
			return collected, nil
		}
		cursor = result.NextCursor
	}
	// The loop hit its page cap, so the walk did not finish. The stored cursor
	// stays where the last complete run left it.
	return collected, nil
}

// catalogStart decides where a walk begins. An empty result means "read the whole
// library".
func catalogStart(cursor, cursorVersion, analyzerVersion string, frames int) string {
	if frames == 0 || cursorVersion != analyzerVersion {
		return ""
	}
	return cursor
}

func (r *runner) pending(photos []apiPhoto) []apiPhoto {
	out := make([]apiPhoto, 0, len(photos))
	for _, photo := range photos {
		if photo.DeletedAt != "" {
			delete(r.state.Frames, photo.ID)
			continue
		}
		if r.state.Versions[photo.ID] == r.cfg.AnalyzerVersion {
			continue
		}
		if !strings.HasPrefix(photo.Mime, "image/") {
			// Videos get grouped by capture time only; there is no still frame to
			// measure, so they neither rank nor carry a quality score.
			if _, ok := r.state.Frames[photo.ID]; !ok {
				taken, _ := parseTime(photo.TakenAt)
				r.state.Frames[photo.ID] = analysis.Frame{ID: photo.ID, AlbumID: photo.AlbumID, TakenAt: taken, Quality: 0, Width: photo.Width, Height: photo.Height}
			}
			r.state.Versions[photo.ID] = r.cfg.AnalyzerVersion
			continue
		}
		out = append(out, photo)
	}
	return out
}

func parseTime(raw string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// analyseWithLease runs analyse while renewing the lease in the background.
// analyse can hold a batch for minutes; the lease TTL is a fraction of that, so
// renewal cannot live at the cycle boundary.
func (r *runner) analyseWithLease(ctx context.Context, photos []apiPhoto) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(r.cfg.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if !r.acquireLease(runCtx) {
					// Someone else took over. Stop writing immediately: letting two
					// workers interleave their projections would flip names and
					// scores back and forth.
					r.log.Warn("lost the lease mid-run, aborting")
					cancel()
					return
				}
			}
		}
	}()
	err := r.analyse(runCtx, photos)
	cancel()
	<-done
	return err
}

// analyse downloads each pending preview, measures it, and queues the face
// provider. Downloads are batched so one signed-URL call covers many photos and
// the URLs are used immediately.
//
// Each batch is submitted as soon as it is measured. A 2000-photo first run takes
// tens of minutes, and holding every result until the end meant two things: no
// visible progress on the server, and a full loss if the cycle was interrupted.
func (r *runner) analyse(ctx context.Context, photos []apiPhoto) error {
	for start := 0; start < len(photos); start += r.cfg.Batch {
		end := start + r.cfg.Batch
		if end > len(photos) {
			end = len(photos)
		}
		slice := photos[start:end]
		ids := make([]string, 0, len(slice))
		for _, photo := range slice {
			ids = append(ids, photo.ID)
		}
		var signed struct {
			Items []struct {
				ID       string `json:"id"`
				URL      string `json:"url"`
				ThumbURL string `json:"thumb_url"`
			} `json:"items"`
		}
		if err := r.client.do(ctx, http.MethodPost, "/api/v1/integrations/media/sign-read",
			map[string]any{"ids": ids, "via": r.cfg.SignVia}, &signed); err != nil {
			return err
		}
		urls := map[string]string{}
		for _, item := range signed.Items {
			urls[item.ID] = item.URL
		}
		for _, photo := range slice {
			if err := r.analyseOne(ctx, photo, urls[photo.ID]); err != nil {
				r.log.Warn("photo failed", "photo", photo.ID, "error", err)
				continue
			}
		}
		if err := r.flush(ctx, photos); err != nil {
			return err
		}
		// Persist after each batch too: the local state is what prevents a
		// restart from re-measuring everything that already succeeded.
		if err := r.state.save(r.cfg.CacheDir); err != nil {
			return fmt.Errorf("save state: %w", err)
		}
	}
	return nil
}

func (r *runner) analyseOne(ctx context.Context, photo apiPhoto, signedURL string) error {
	if signedURL == "" {
		return errors.New("no signed url")
	}
	img, err := r.download(ctx, signedURL)
	if err != nil {
		return err
	}
	taken, ok := parseTime(photo.TakenAt)
	if !ok {
		taken = time.Now().UTC()
	}
	quality := analysis.Evaluate(img)
	r.state.Frames[photo.ID] = analysis.Frame{
		ID: photo.ID, AlbumID: photo.AlbumID, TakenAt: taken,
		DHash: analysis.DHash(img), Quality: quality.Score,
		Width: photo.Width, Height: photo.Height,
	}
	r.state.Versions[photo.ID] = r.cfg.AnalyzerVersion
	r.dirty[photo.ID] = true
	if r.cfg.FaceProviderURL != "" {
		r.detectFaces(ctx, photo, signedURL)
	}
	return nil
}

func (r *runner) download(ctx context.Context, signedURL string) (image.Image, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, signedURL, nil)
	if err != nil {
		return nil, err
	}
	response, err := r.client.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return nil, fmt.Errorf("download: %d", response.StatusCode)
	}
	img, _, err := image.Decode(response.Body)
	return img, err
}
