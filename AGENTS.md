# AGENTS.md

Guidance for coding agents working in this repository. Read this before changing
code. The release procedure lives in
[docs/08-release-workflow.md](./docs/08-release-workflow.md); the design-notes
index is [docs/README.md](./docs/README.md).

## What this project is

A self-hosted family photo album: one Go binary serving a React frontend, SQLite
for metadata, and **any S3-compatible bucket** for the bytes. There is no account
system — a family passphrase and an admin passphrase, plus a per-browser display
name used only as a label.

The product is deliberately narrow: no account system, no mobile app, no
server-side media pipeline. Requests that turn it into Immich should be pushed
back rather than implemented.

There is one **optional analysis module**, off by default and specified in
[docs/11-ai-analysis.md](./docs/11-ai-analysis.md): an external worker reads
1600px previews from the bucket, computes burst grouping, quality ranking,
tags and face embeddings, and writes small results back through
`/api/v1/integrations/*`. It is gated by `INTEGRATION_TOKEN` (unset = the routes
do not exist) and `FACE_ENABLED`. Keep it that way: the module must remain
removable, must never move image bytes through the application server, and must
never store embeddings or face pixels in the main database.

## Commands

The host has **no `go` and no `pnpm`**; both run through Docker, which is also how
CI runs them. Keep the toolchain versions in step with `go.mod` and
`web/package.json`.

```bash
# Go: format, vet, tests (CI also runs them with -race)
docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine \
  sh -c 'gofmt -w cmd internal && go vet ./... && go test ./...'

# Frontend: type-check and production build
docker run --rm -e CI=true -v "$PWD/web":/src -w /src node:22-alpine \
  sh -c 'corepack enable && corepack prepare pnpm@10.28.2 --activate && pnpm install --frozen-lockfile && pnpm build'

# Frontend unit tests (vitest). CI does NOT run these — run them yourself
docker run --rm -v "$PWD/web":/src -w /src node:22-alpine \
  sh -c 'corepack enable && corepack prepare pnpm@10.28.2 --activate && pnpm install --frozen-lockfile && pnpm test'

# Run the app locally (needs a bucket; development mode accepts plain HTTP)
cp .env.example .env    # fill in S3 credentials and both passphrases
APP_ENV=development docker compose up -d --build
```

After the first start, write the storage CORS rule once, as an admin:

```bash
curl -X PUT http://localhost:8080/api/v1/storage/cors \
  -H 'Content-Type: application/json' -H 'Origin: http://localhost:8080' \
  --cookie 'cg_session=<admin session>' -d '{}'
```

Images are published and shipped with `scripts/quick-ship.sh`; read
[docs/08-release-workflow.md](./docs/08-release-workflow.md) before using it.

## The one invariant that matters

**Photos never pass through the application server.** Browsers upload directly to
the bucket with presigned URLs, and read back through presigned URLs that expire
in minutes. Never add a server-side upload proxy, and never re-encode an original.
Thumbnails and previews are generated in the browser and stored as separate
objects; originals stay byte-identical.

Any change touching originals, object keys, or signing needs a note in the commit
about what happens on failure.

## Invariants that are easy to break

**Schema changes are additive and idempotent.** Add an `ALTER TABLE ... ADD COLUMN`
next to the existing ones in `internal/database/database.go`, tolerate "duplicate
column name", and never rewrite or drop a column in place. The app must start
cleanly against a database created by any previous release — verify that by
running the new image against an old data volume.

**Every user-visible string is bilingual.** Backend messages live in
`internal/i18n`; frontend strings in `web/src/lib/i18n.tsx` and need both `en` and
`zh` entries. No hardcoded UI text.

**Soft delete, not hard delete.** `photos.deleted_at` and `albums.deleted_at`
gate every read path. Deleting means stamping `deleted_at`, clearing the album
cover if it pointed at that photo, and invalidating download archives that
packaged it. Permanence happens only in the trash worker, and it removes S3
objects **before** database rows so a failure never orphans an object.

**CSP is `script-src 'self' 'wasm-unsafe-eval'`.** The `wasm-unsafe-eval` is
required by the HEIC decoder. It permits WebAssembly compilation, not `eval()` of
JavaScript — do not widen it to `'unsafe-eval'`.

**Duplicates are compared by exact bytes, per album.** The browser hashes each
file in a worker and the server refuses a second copy in the same album unless the
user explicitly allows it. Never reject silently: a wrong silent skip reads as
"my photo vanished".

**Never trust the client name.** `contributor` and `deleted_by` come from
localStorage and are only labels. There is no authenticated identity behind them,
so do not use them for authorization.

**The analysis module is a projection, not a second source of truth.** Person ids
and burst group ids are minted by the main server; the worker may only claim them.
Every AI write carries `origin='ai'` and may only overwrite rows with
`locked=0`. Human decisions (naming, merges, rejecting a match, choosing a
better burst frame, marking a cluster as a passer-by) live in the main database
and are never rolled back by a re-run; `suspect_by` records who made the call,
and the worker must skip any row where it says `user`. See
`docs/11-ai-analysis.md` before touching any of these tables.

## Repository layout

| Path | Responsibility |
| --- | --- |
| `cmd/server` | Entry point, config, graceful shutdown |
| `cmd/worker` | Optional analysis worker: catalogue polling, burst grouping, results |
| `internal/analysis` | Pure image maths used by the worker: dHash, quality, grouping, matching |
| `face/` | Optional Python face service (`FACE_PROVIDER_URL`); no model weights in git |
| `compose.worker.yaml` | Deployment for the worker + face pair on a second machine |
| `internal/config` | Every environment variable and production validation |
| `internal/database` | Schema and migrations |
| `internal/httpapi` | Routes, auth, albums, invites, shares, uploads, downloads, dedup, trash |
| `internal/i18n` | Backend message catalogue |
| `internal/storage` | Generic S3 adapter: signing, multipart, HEAD, Copy, Delete |
| `web/src/lib` | API client, i18n, hashing, decoding, identity |
| `web/src/components` | Pages and dialogs |
| `docs/04..11` | Design notes: dedup, trash, HEIC, EXIF time, release workflow, analysis module |
| `docs/01..03` | Historical archive (PRD, pre-Garage design) — not current config |

Design notes explain the trade-offs and the approaches that were rejected. Read
the relevant one before reworking an area, so a settled decision is not reopened
by accident.

## Definition of done

Before saying a change works:

- `gofmt` clean, `go vet`, `go test` — all three, as in Commands above.
- `pnpm build` (strict TypeScript: unused locals and unused imports fail it) and
  `pnpm test`. CI runs only the build, so **the vitest suite is your job**.
- If the change has runtime behaviour, start the app and use it. A passing build
  has already hidden a total feature failure here once: the HEIC decoder
  compiled and downloaded fine, but `script-src 'self'` blocked
  `WebAssembly.instantiate` and decoding failed only in the browser.

## Local environment notes

These describe the development machine, not the product.

| | |
| --- | --- |
| No `go` or `pnpm` on the host | Run both through Docker; commands are above |
| `web/node_modules` is broken | `/tmp` copy + container, do not run `pnpm` in the repo |
| `gh` lives in `~/.local/bin` | `export PATH="$HOME/.local/bin:$PATH"` |
| Port 8080 is taken | The local app runs on **8090** |
| Local instance uses real credentials | `.env` is gitignored; never commit it |
| SQLite runs in WAL mode | Reading a copied `gallery.db` returns stale data; mount the data volume instead |

## Working style

- One concern per commit, Conventional Commits, explain **why** in the body.
- Do not commit `.env`, `*.db`, `node_modules`, or `tsbuildinfo`.
- Prefer fixing the cause over adding a workaround; the codebase is small enough
  to stay correct.
- When a verification step cannot be done (no browser, no bucket), say so
  explicitly instead of implying it passed.
- Do not add a second source of truth for a decision that already lives in the
  database — write a migration and a test instead.
