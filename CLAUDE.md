# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Naming

The product is branded **Dionysus** (README, UI), but the Go module, binary, and
Docker image are all `cloud-slides`. They refer to the same thing — don't "fix"
the mismatch.

## Commands

Task runner is `just` (see `Justfile`, capital J). Common recipes:

```
just start        # build Go binary + run in foreground (HTTP :8080, SSH :2222)
just start-bg     # run in background via scripts/server.sh (PID in .server.pid, logs data/server.log)
just stop         # stop background server
just build-go     # go build -o bin/cloud-slides ./cmd/cloud-slides/
just build        # nix build .#default
just test         # go test -v ./...
just validate     # test + go vet + nix flake check
just docker-build / docker-run / docker-stop
just clean        # rm bin result data .server.pid
```

Run a single test: `go test -v -run TestName ./internal/web/` (packages with tests:
`internal/{db,web,mcp,importer}`).

Dev env: Nix flake + `devenv.nix`. Go 1.26.

## Runtime dependency: the `git` CLI

Git sync shells out to the `git` binary (`internal/git/git.go` — `git clone --depth 1`
/ `git pull`), not a Go library. The `git` executable must be on PATH at runtime;
the Dockerfile installs it in the builder stage only, so verify runtime images have it
if you touch that path.

SQLite is CGO-free (`modernc.org/sqlite`) — binaries cross-compile with `CGO_ENABLED=0`.

## Architecture

Single process. `cmd/cloud-slides/main.go` wires everything and runs four subsystems
concurrently against one shared `*db.Client`:

1. **HTTP server** (`internal/web`) — the bulk of the app. `web.go` is a ~3200-line
   monolith holding every HTTP handler *and* the embedded HTML/JS frontend (Reveal.js
   presenter, Monaco editor, Gruvbox themes) as Go string templates. Routes registered
   in `NewServer`: public views (`/p/<id>`, `/p/raw/<id>`), auth
   (`/login`, `/auth/github`, `/auth/demo`, `/auth/register`), authed pages
   (`/dashboard`, `/settings`), JSON API under `/api/*` (guarded by `requireAuthAPI`),
   and `/mcp`.
2. **SSH server** (`internal/ssh`) — Charm Wish + Bubble Tea TUI presenter. Ed25519 host
   key auto-generated into the data dir on first boot (`ensureSSHHostKey` in main.go).
3. **Git sync loop** (`internal/git`) — background goroutine, pulls every 5 min, clones
   repos into the data dir, upserts decks into the DB.
4. **MCP server** (`internal/mcp`) — JSON-RPC 2.0 over HTTP at `/mcp` for AI agents.
   `internal/mcp/` is a newly extracted package (untracked in git at time of writing).

Graceful shutdown on SIGINT/SIGTERM: cancels the sync context and closes the SSH server.

### Data model (`internal/db/db.go`)

SQLite tables created on `NewClient`: `users`, `git_sources`, `presentations`,
`settings` (key/value). Presentations are Markdown; each has a `source_type`
(manual / git / import). Auth supports native email+password (bcrypt) and GitHub OAuth2;
there's also a demo/staff login when `GITHUB_CLIENT_ID` is unset.

### MCP auth (`internal/mcp/mcp.go`)

Gated by the `mcp_enabled` setting. If an `mcp_api_key` setting is configured, requests
must supply it via `X-API-Key` header, `Authorization: Bearer <key>`, or `?api_key=`.
Tools: list/get/create/update/delete presentations, `seed_multimedia_demo`,
`present_slide`, `download_presentation`. The key is generated from `/settings`.

### Import (`internal/importer`)

PPTX → Markdown parsing, and Google Slides via OAuth export-to-pptx
(`docs.google.com/.../export/pptx`).

## Config

Flags (see main.go): `--http=:8080`, `--ssh=:2222`, `--db=data/cloud-slides.db`,
`--data-dir=data`. The **data dir** holds the SQLite DB, the SSH host key, and all
cloned git repos — persist it (Docker mounts `/app/data` as a volume).

Env: `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET`, `GITHUB_REDIRECT_URL` for OAuth.
