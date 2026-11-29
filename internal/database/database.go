package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

func Open(ctx context.Context, path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE albums ADD COLUMN cover_photo_id TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		db.Close()
		return nil, fmt.Errorf("migrate album cover: %w", err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE photos ADD COLUMN contributor TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		db.Close()
		return nil, fmt.Errorf("migrate photo contributor: %w", err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE upload_sessions ADD COLUMN contributor TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		db.Close()
		return nil, fmt.Errorf("migrate upload contributor: %w", err)
	}
	// Dedup: content_hash is the SHA-256 of the original bytes. dedup_key carries
	// the uniqueness so that content_hash stays a plain record. A NULL dedup_key
	// means "the user explicitly asked to add this duplicate"; SQLite allows many
	// NULLs in a UNIQUE index, so those rows never collide.
	for _, statement := range []string{
		`ALTER TABLE photos ADD COLUMN content_hash TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE photos ADD COLUMN dedup_key TEXT`,
		`ALTER TABLE upload_sessions ADD COLUMN content_hash TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE upload_sessions ADD COLUMN allow_duplicate INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE submission_items ADD COLUMN content_hash TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			db.Close()
			return nil, fmt.Errorf("migrate dedup column: %w", err)
		}
	}
	// Soft-deleted rows drop out of the index, so a photo in the trash never
	// blocks uploading the same bytes again.
	for _, statement := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS photos_album_dedup ON photos(album_id, dedup_key) WHERE dedup_key IS NOT NULL AND deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS photos_content_hash ON photos(content_hash) WHERE content_hash <> ''`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate dedup index: %w", err)
		}
	}
	// Trash: deleted_at already existed and every read path filters it. These
	// columns only record who deleted a photo and which batch it belonged to, so
	// deleting a whole album can be restored atomically.
	for _, statement := range []string{
		`ALTER TABLE photos ADD COLUMN deleted_by TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE photos ADD COLUMN trash_batch TEXT NOT NULL DEFAULT ''`,
		`CREATE INDEX IF NOT EXISTS photos_trash ON photos(deleted_at) WHERE deleted_at IS NOT NULL`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			db.Close()
			return nil, fmt.Errorf("migrate trash column: %w", err)
		}
	}
	// Capture time read from EXIF travels with the pending upload so the photo
	// row can sort by when it was taken rather than when it was uploaded.
	for _, statement := range []string{
		`ALTER TABLE upload_sessions ADD COLUMN taken_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE submission_items ADD COLUMN taken_at TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			db.Close()
			return nil, fmt.Errorf("migrate taken_at column: %w", err)
		}
	}
	// Upload queue: client_mtime lets a resumed browser re-identify a local file
	// by name+size+mtime before it has recomputed the SHA-256, so an interrupted
	// batch can continue instead of starting over. The index backs the pending
	// list that powers "you have N unfinished uploads".
	for _, statement := range []string{
		`ALTER TABLE upload_sessions ADD COLUMN client_mtime INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX IF NOT EXISTS upload_sessions_pending ON upload_sessions(actor_hash, status, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS upload_sessions_status ON upload_sessions(status, created_at)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			db.Close()
			return nil, fmt.Errorf("migrate upload queue: %w", err)
		}
	}
	// Optional analysis module (docs/11-ai-analysis.md). These tables hold only
	// the two things the main database owns: the user's decisions (names, merges,
	// rejections, a manually chosen best frame) and the small visible results
	// (scores, groups, tags, face boxes). Embeddings and every other large piece
	// of algorithm state stay in the worker, which may be deleted at any time.
	//
	// All of this is additive and unused unless INTEGRATION_TOKEN is configured:
	// no existing query joins these tables, so a database that never runs the
	// worker behaves exactly as before.
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS people (
		 id TEXT PRIMARY KEY, label TEXT NOT NULL DEFAULT '',
		 cover_photo_id TEXT NOT NULL DEFAULT '', merged_into TEXT NOT NULL DEFAULT '',
		 deleted_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS people_updated ON people(updated_at)`,
		`CREATE TABLE IF NOT EXISTS photo_people (
		 photo_id TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
		 person_id TEXT NOT NULL REFERENCES people(id),
		 origin TEXT NOT NULL DEFAULT 'ai', state TEXT NOT NULL DEFAULT 'suggested',
		 score REAL NOT NULL DEFAULT 0, bbox TEXT NOT NULL DEFAULT '',
		 locked INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL,
		 PRIMARY KEY (photo_id, person_id))`,
		`CREATE INDEX IF NOT EXISTS photo_people_person ON photo_people(person_id, state)`,
		`CREATE INDEX IF NOT EXISTS photo_people_updated ON photo_people(updated_at)`,
		`CREATE TABLE IF NOT EXISTS burst_groups (
		 id TEXT PRIMARY KEY, album_id TEXT NOT NULL REFERENCES albums(id),
		 group_key TEXT NOT NULL, size INTEGER NOT NULL DEFAULT 0,
		 best_photo_id TEXT NOT NULL DEFAULT '', best_score REAL,
		 manual INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
		 UNIQUE (album_id, group_key))`,
		`CREATE TABLE IF NOT EXISTS photo_burst (
		 photo_id TEXT PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
		 group_id TEXT NOT NULL REFERENCES burst_groups(id), rank INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS photo_burst_group ON photo_burst(group_id, rank)`,
		`CREATE TABLE IF NOT EXISTS photo_tags (
		 photo_id TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
		 tag TEXT NOT NULL, origin TEXT NOT NULL DEFAULT 'ai',
		 confidence REAL NOT NULL DEFAULT 0, created_at TEXT NOT NULL,
		 PRIMARY KEY (photo_id, tag))`,
		`CREATE INDEX IF NOT EXISTS photo_tags_tag ON photo_tags(tag)`,
		`CREATE TABLE IF NOT EXISTS photo_analysis (
		 photo_id TEXT PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
		 analyzer_version TEXT NOT NULL, face_count INTEGER NOT NULL DEFAULT 0,
		 quality REAL, analyzed_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS people_links (
		 a TEXT NOT NULL, b TEXT NOT NULL, kind TEXT NOT NULL,
		 created_at TEXT NOT NULL, PRIMARY KEY (a, b, kind))`,
		`CREATE TABLE IF NOT EXISTS people_merge_log (
		 id TEXT PRIMARY KEY, merged_id TEXT NOT NULL, into_id TEXT NOT NULL,
		 moved_rows INTEGER NOT NULL DEFAULT 0, moved_ids TEXT NOT NULL DEFAULT '[]',
		 created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS worker_lease (
		 id TEXT PRIMARY KEY, owner TEXT NOT NULL DEFAULT '',
		 expires_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate analysis: %w", err)
		}
	}
	// Columns added after the table above first shipped. Tolerating "duplicate
	// column name" is what lets an existing database start on a newer release.
	for _, statement := range []string{
		`ALTER TABLE people_merge_log ADD COLUMN moved_ids TEXT NOT NULL DEFAULT '[]'`,
		// How good a photograph is as this person's avatar, and the property that
		// needs a face model to compute. Separate columns rather than one opaque
		// number: frontalness cannot be recomputed from anything else in the
		// database, so keeping it makes a future re-weighting a query change
		// instead of a full re-analysis of every photograph.
		`ALTER TABLE photo_people ADD COLUMN frontal REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE photo_people ADD COLUMN cover_score REAL NOT NULL DEFAULT 0`,
		// A cluster with one photograph and no resemblance to anyone named is a
		// bystander far more often than it is a relative. It is a flag, not a
		// deletion: the centroid stays, so the same person is still matched when
		// they appear again, and one photograph is not enough evidence to throw
		// away a row that a human may still want.
		`ALTER TABLE people ADD COLUMN suspect INTEGER NOT NULL DEFAULT 0`,
		// bumped whenever a person's links change by a human action. The worker
		// keeps a centroid per person — an average, not the individual faces — so
		// removing a wrong link cannot be undone by subtraction. A changed epoch
		// tells the worker to throw the average away and measure that person's
		// photographs again, which is the only way to recompute it.
		`ALTER TABLE people ADD COLUMN centroid_epoch INTEGER NOT NULL DEFAULT 0`,
		// Who set the bystander flag: 'ai' or 'user'. Without this the worker cannot
		// tell its own guess from a person's decision, so it recomputes over the top
		// of a manual mark and the person sees their choice undone a minute later.
		// The rest of this feature already holds that a human answer outlives every
		// automated run; this column is what makes that true here.
		`ALTER TABLE people ADD COLUMN suspect_by TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			db.Close()
			return nil, fmt.Errorf("migrate analysis column: %w", err)
		}
	}
	return db, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS albums (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
 cover_key TEXT NOT NULL DEFAULT '', cover_photo_id TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL, deleted_at TEXT
);
CREATE TABLE IF NOT EXISTS photos (
 id TEXT PRIMARY KEY, album_id TEXT NOT NULL REFERENCES albums(id), name TEXT NOT NULL,
 original_key TEXT NOT NULL UNIQUE, preview_key TEXT NOT NULL, thumb_key TEXT NOT NULL,
 mime TEXT NOT NULL, size INTEGER NOT NULL, width INTEGER NOT NULL DEFAULT 0, height INTEGER NOT NULL DEFAULT 0,
 contributor TEXT NOT NULL DEFAULT '', taken_at TEXT NOT NULL, created_at TEXT NOT NULL, deleted_at TEXT
);
CREATE INDEX IF NOT EXISTS photos_album_taken ON photos(album_id, deleted_at, taken_at DESC, id DESC);
CREATE TABLE IF NOT EXISTS sessions (
 token_hash TEXT PRIMARY KEY, role TEXT NOT NULL, expires_at TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS shares (
 id TEXT PRIMARY KEY, album_id TEXT NOT NULL REFERENCES albums(id), token_hash TEXT NOT NULL UNIQUE,
 created_by TEXT NOT NULL, expires_at TEXT, revoked_at TEXT, created_at TEXT NOT NULL, view_count INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS collections (
 id TEXT PRIMARY KEY, album_id TEXT NOT NULL REFERENCES albums(id), name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
 token_hash TEXT NOT NULL UNIQUE, status TEXT NOT NULL DEFAULT 'active', expires_at TEXT,
 batch_limit INTEGER NOT NULL DEFAULT 20, allow_message INTEGER NOT NULL DEFAULT 1, created_by TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS collection_sessions (
 token_hash TEXT PRIMARY KEY, collection_id TEXT NOT NULL REFERENCES collections(id), display_name TEXT NOT NULL,
 expires_at TEXT NOT NULL, created_at TEXT NOT NULL
);
-- Invites are signed links that grant a family session: whoever holds one can
-- join the library without typing the family passphrase. The token lives only
-- in the URL fragment, is stored hashed here, and can be revoked individually.
CREATE TABLE IF NOT EXISTS invites (
 id TEXT PRIMARY KEY, token_hash TEXT NOT NULL UNIQUE, created_by TEXT NOT NULL,
 expires_at TEXT NOT NULL, revoked_at TEXT, use_count INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS submission_items (
 id TEXT PRIMARY KEY, collection_id TEXT NOT NULL REFERENCES collections(id), session_hash TEXT NOT NULL,
 contributor TEXT NOT NULL, message TEXT NOT NULL DEFAULT '', name TEXT NOT NULL,
 original_key TEXT NOT NULL UNIQUE, preview_key TEXT NOT NULL, thumb_key TEXT NOT NULL,
 mime TEXT NOT NULL, size INTEGER NOT NULL, width INTEGER NOT NULL DEFAULT 0, height INTEGER NOT NULL DEFAULT 0,
 photo_id TEXT UNIQUE, status TEXT NOT NULL DEFAULT 'pending', created_at TEXT NOT NULL, imported_at TEXT
);
CREATE INDEX IF NOT EXISTS submissions_collection ON submission_items(collection_id, status, created_at DESC);
CREATE TABLE IF NOT EXISTS download_jobs (
 id TEXT PRIMARY KEY, scope_type TEXT NOT NULL, scope_id TEXT NOT NULL, owner_hash TEXT NOT NULL,
 mode TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'queued', photo_ids TEXT NOT NULL DEFAULT '[]',
 progress INTEGER NOT NULL DEFAULT 0, file_count INTEGER NOT NULL DEFAULT 0, total_bytes INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, expires_at TEXT
);
CREATE TABLE IF NOT EXISTS download_packages (
 id TEXT PRIMARY KEY, job_id TEXT NOT NULL REFERENCES download_jobs(id), part_no INTEGER NOT NULL,
 object_key TEXT NOT NULL, size INTEGER NOT NULL, file_count INTEGER NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS upload_sessions (
 id TEXT PRIMARY KEY, scope_type TEXT NOT NULL, scope_id TEXT NOT NULL, actor_hash TEXT NOT NULL,
 original_key TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, mime TEXT NOT NULL,
 width INTEGER NOT NULL DEFAULT 0, height INTEGER NOT NULL DEFAULT 0, message TEXT NOT NULL DEFAULT '',
 contributor TEXT NOT NULL DEFAULT '',
 cos_upload_id TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'pending', created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS jobs_status ON download_jobs(status, created_at);
`

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
