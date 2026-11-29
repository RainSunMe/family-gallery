package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"github.com/RainSunMe/family-gallery/internal/analysis"
)

// Payloads mirror the integration API exactly (internal/httpapi/integrations.go).
type resultsPayload struct {
	Version  string          `json:"version"`
	Owner    string          `json:"owner"`
	Producer string          `json:"producer"`
	Analysis []analysisEntry `json:"analysis"`
	Bursts   []burstEntry    `json:"bursts"`
	People   []peopleEntry   `json:"people"`
}

type analysisEntry struct {
	PhotoID   string   `json:"photo_id"`
	FaceCount int      `json:"face_count"`
	Quality   *float64 `json:"quality"`
}

type burstMember struct {
	PhotoID string `json:"photo_id"`
	Rank    int    `json:"rank"`
}

type burstEntry struct {
	AlbumID     string        `json:"album_id"`
	GroupKey    string        `json:"group_key"`
	BestPhotoID string        `json:"best_photo_id"`
	BestScore   float64       `json:"best_score"`
	Members     []burstMember `json:"members"`
}

type peopleEntry struct {
	PhotoID  string  `json:"photo_id"`
	PersonID string  `json:"person_id"`
	Score    float64 `json:"score"`
	BBox     string  `json:"bbox"`
	State    string  `json:"state"`
}

// analysisEntries reports only the photos this cycle measured, so a quiet poll
// stays quiet instead of re-upserting the whole library every interval.
func (r *runner) analysisEntries(photos []apiPhoto) []analysisEntry {
	out := make([]analysisEntry, 0, len(r.dirty))
	for _, photo := range photos {
		if !r.dirty[photo.ID] {
			continue
		}
		frame, ok := r.state.Frames[photo.ID]
		if !ok {
			continue
		}
		quality := frame.Quality
		out = append(out, analysisEntry{PhotoID: photo.ID, FaceCount: r.faceCounts[photo.ID], Quality: &quality})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PhotoID < out[j].PhotoID })
	return out
}

// bursts recomputes groups from every frame the worker knows about and posts
// only the groups whose membership changed. Groups that disappeared are posted
// empty so the server can drop them: a "1/7" badge with six purged frames is a
// worse lie than no badge at all.
func (r *runner) bursts() []burstEntry {
	frames := make([]analysis.Frame, 0, len(r.state.Frames))
	for _, frame := range r.state.Frames {
		frames = append(frames, frame)
	}
	groups := analysis.BuildGroups(frames, analysis.DefaultGroupOptions())
	current := map[string][]string{}
	out := make([]burstEntry, 0)
	for _, group := range groups {
		members := make([]burstMember, 0, len(group.Frames))
		ids := make([]string, 0, len(group.Frames))
		for rank, frame := range group.Frames {
			members = append(members, burstMember{PhotoID: frame.ID, Rank: rank})
			ids = append(ids, frame.ID)
		}
		sort.Strings(ids)
		current[group.Key] = ids
		if equalIDs(r.state.Groups[group.Key], ids) {
			continue
		}
		out = append(out, burstEntry{
			AlbumID:     group.AlbumID,
			GroupKey:    group.Key,
			BestPhotoID: group.Frames[0].ID,
			BestScore:   group.Frames[0].Quality,
			Members:     members,
		})
	}
	for key, ids := range r.state.Groups {
		if _, ok := current[key]; ok {
			continue
		}
		// The group no longer exists locally. Its album is unknown here, so the
		// server is told through the membership list only; an empty post is
		// matched by group_key within the album the server already holds.
		album := r.groupAlbum(ids)
		if album == "" {
			continue
		}
		out = append(out, burstEntry{AlbumID: album, GroupKey: key})
	}
	for key, ids := range current {
		if !equalIDs(r.state.Groups[key], ids) {
			r.state.Groups[key] = ids
		}
	}
	for key := range r.state.Groups {
		if _, ok := current[key]; !ok {
			delete(r.state.Groups, key)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AlbumID != out[j].AlbumID {
			return out[i].AlbumID < out[j].AlbumID
		}
		return out[i].GroupKey < out[j].GroupKey
	})
	return out
}

// groupAlbum recovers the album of a group that no longer exists by looking at
// any member it used to hold.
func (r *runner) groupAlbum(ids []string) string {
	for _, id := range ids {
		if frame, ok := r.state.Frames[id]; ok {
			return frame.AlbumID
		}
	}
	return ""
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// detectFaces asks the face provider for embeddings and files each one. The
// provider is a separate service because face models are the part that cannot
// run on a small box; everything else here is plain Go.
func (r *runner) detectFaces(ctx context.Context, photo apiPhoto, signedURL string) {
	var result struct {
		Faces []analysis.Face `json:"faces"`
	}
	err := r.client.doAbsolute(ctx, http.MethodPost, r.cfg.FaceProviderURL,
		map[string]any{"photo_id": photo.ID, "url": signedURL}, &result)
	if err != nil {
		r.log.Warn("face provider failed", "photo", photo.ID, "error", err)
		return
	}
	count := 0
	for _, face := range result.Faces {
		if face.Score < 0.6 || face.Box.W < 0.04 || face.Box.H < 0.04 {
			// Small or uncertain detections poison a centroid: skip them rather
			// than let noise vote on who someone is.
			continue
		}
		vector := analysis.Normalize(face.Embedding)
		if vector == nil {
			continue
		}
		count++
		r.assign(photo, face, vector)
	}
	r.faceCounts[photo.ID] = count
}

// assign files one face. Known membership seeds the centroid; otherwise the
// face is matched against the roster and, failing that, a new person is claimed
// from the server (never minted locally).
func (r *runner) assign(photo apiPhoto, face analysis.Face, vector []float32) {
	// Seeding: the server already says this photo belongs to someone. Add the
	// embedding and stop — re-proposing it would just be noise.
	for _, personID := range r.links[photo.ID] {
		if r.state.Rejected[photo.ID+"|"+personID] {
			continue
		}
		centroid := r.state.Centroids[personID]
		centroid.PersonID = personID
		r.state.Centroids[personID] = analysis.Merge(centroid, vector, 200)
		return
	}

	roster := make([]analysis.Centroid, 0, len(r.state.Centroids))
	for _, centroid := range r.state.Centroids {
		roster = append(roster, centroid)
	}
	sort.Slice(roster, func(i, j int) bool { return roster[i].PersonID < roster[j].PersonID })

	match, ok := analysis.Classify(vector, roster)
	if ok && match.Similarity >= analysis.LowSimilarity {
		if r.state.Rejected[photo.ID+"|"+match.PersonID] || r.state.Locked[photo.ID+"|"+match.PersonID] {
			return
		}
		// Only a confident, unambiguous match is allowed to move the centroid.
		//
		// Merging on LowSimilarity (0.30) was the bug that produced a single
		// "person" holding 377 photos: every marginal face dragged the average
		// toward itself, the centroid widened, and the next marginal face matched
		// it more easily, so the cluster grew without bound. The middle band is a
		// question for a human, and until it is answered the answer must not
		// change the question.
		confident := match.Similarity >= analysis.HighSimilarity && !match.Ambiguous
		if confident {
			centroid := r.state.Centroids[match.PersonID]
			centroid.PersonID = match.PersonID
			r.state.Centroids[match.PersonID] = analysis.Merge(centroid, vector, 200)
		}
		r.faces = append(r.faces, peopleEntry{
			PhotoID: photo.ID, PersonID: match.PersonID, Score: match.Similarity,
			BBox: face.Box.String(), State: "suggested",
		})
		return
	}

	// Nobody looks like this. Claim an id from the server: identities are the
	// main database's to create, so a lost worker can never leave a dangling
	// person behind.
	personID, err := r.claimPerson()
	if err != nil {
		r.log.Warn("claim person failed", "error", err)
		return
	}
	r.state.Centroids[personID] = analysis.Centroid{PersonID: personID, Vector: vector, Count: 1}
	r.faces = append(r.faces, peopleEntry{
		PhotoID: photo.ID, PersonID: personID, Score: 1,
		BBox: face.Box.String(), State: "suggested",
	})
}

func (r *runner) claimPerson() (string, error) {
	var response struct {
		Items []string `json:"items"`
	}
	if err := r.client.do(context.Background(), http.MethodPost, "/api/v1/integrations/people",
		map[string]any{"count": 1, "producer": r.cfg.AnalyzerVersion}, &response); err != nil {
		return "", err
	}
	if len(response.Items) == 0 {
		return "", fmt.Errorf("claim returned no id")
	}
	return response.Items[0], nil
}

// doAbsolute posts to a URL that is not under the gallery base, such as the face
// provider. It deliberately does not carry the integration token.
func (c *client) doAbsolute(ctx context.Context, method, target string, input, output any) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("face provider: %d", response.StatusCode)
	}
	if output == nil {
		return nil
	}
	return json.NewDecoder(response.Body).Decode(output)
}
