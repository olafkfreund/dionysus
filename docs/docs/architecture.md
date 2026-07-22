---
layout: default
title: Architecture
description: How Dionysus is structured - four concurrent subsystems sharing one SQLite database, the data model, and the request flows.
permalink: /docs/architecture/
---

# Architecture

Dionysus is a single process. `main` parses configuration, ensures the data
directory and an SSH host key exist, opens the database, and then starts four
subsystems that run concurrently against one shared database client. Shutdown is
graceful: a signal cancels the background context and closes the SSH server.

## The four subsystems

### 1. HTTP server (`internal/web`)

The largest subsystem. It serves the web presenter (Reveal.js with Gruvbox themes),
the Monaco Markdown editor, the dashboard, the settings page, authentication, the
JSON API under `/api/*`, and the public deck view at `/p/<id>`. The frontend is
delivered as HTML and JavaScript templates embedded directly in the Go binary, so
there are no static assets to ship separately.

### 2. SSH server (`internal/ssh`)

A presentation server built on the Charm toolkit - Wish for the SSH layer, Bubble
Tea for the interactive model, and Glamour for Markdown rendering in the terminal.
Any SSH client can connect and page through a deck. The Ed25519 host key is
generated into the data directory on first start if it is not already present.

### 3. Git sync loop (`internal/git`)

A background goroutine that wakes on an interval, reads the configured Git sources
from the database, and for each one clones or pulls the repository and updates the
corresponding deck from a Markdown file on a branch. Each per-repository sync is
bounded by a timeout so one slow remote cannot stall the loop.

### 4. MCP server (`internal/mcp`)

A JSON-RPC 2.0 server implementing the Model Context Protocol, exposed over HTTP at
`/mcp`. It lets AI agents drive the system with a set of tools: list, get, create,
update, and delete presentations, plus seeding a demo deck, previewing a specific
slide, and downloading raw Markdown. Access is gated by a setting and, when
configured, an API key supplied via the `X-API-Key` header, an `Authorization:
Bearer` header, or an `api_key` query parameter.

## Shared state

All four subsystems talk to one `*db.Client` wrapping a SQLite database. There is no
message bus and no internal service boundary; the database is the integration point.
This is deliberate. For a single-node, self-hosted tool, a shared database is the
simplest thing that gives every subsystem a consistent view, and it keeps the whole
system in one process that is easy to run and reason about.

## Data model

SQLite, through the CGO-free `modernc.org/sqlite` driver. Four tables:

| Table | Holds |
| --- | --- |
| `users` | Accounts. Email and password hash, or an OAuth provider identity. |
| `git_sources` | Configured repositories: URL, branch, file path, auto-sync flag, last-synced time. |
| `presentations` | Decks. Markdown content, title, owner, and a source type (manual, git, import, or mcp). |
| `settings` | Key and value pairs for runtime configuration such as MCP enablement, the MCP API key, and OAuth settings. |

The `settings` table is what lets the MCP server and OAuth be configured from the
web UI at runtime rather than only from environment variables.

## Authentication

Three paths, all resolving to a server-side session and a `session_token` cookie:

- **Email and password**, with bcrypt password hashing.
- **GitHub OAuth2**, enabled when client credentials are configured either through
  environment variables or through the settings page.
- **A demo login**, available when no OAuth credentials are configured, so the tool
  is usable out of the box.

Sessions are held in an in-memory map guarded by a read/write mutex. Because sessions
are in memory, restarting the process signs everyone out; for a single-node
self-hosted deployment that is an acceptable trade for not needing a session store.

## Import pipeline (`internal/importer`)

Two import sources, both normalizing to Markdown:

- **PowerPoint (`.pptx`)** is a ZIP of XML. The importer opens the archive, finds
  the slide XML parts in order, extracts the text runs from each shape, and emits
  Markdown with slides separated by `---`.
- **Google Slides** is fetched by exporting the presentation as `.pptx` through
  Google's export endpoint (using an OAuth token when available) and then running it
  through the same PowerPoint path.

## Runtime footprint

Because SQLite is CGO-free and the frontend is embedded, the build produces a single
statically linked binary with no system libraries to install. The provided
multi-stage `Dockerfile` builds with `CGO_ENABLED=0` and ships a minimal image. The
one external runtime dependency is the `git` command-line tool, which the Git sync
loop shells out to; the container image installs it.

## Request flows

**Viewing a deck in the browser:** the client requests `/p/<id>`; the HTTP server
loads the deck from the database and renders it into the Reveal.js template.

**Presenting over SSH:** the client connects on port 2222; the SSH server starts a
Bubble Tea program that loads decks from the database and renders the current slide
with Glamour.

**An agent creating a deck:** the agent POSTs a JSON-RPC `tools/call` for
`create_presentation` to `/mcp`; the MCP server validates the API key, writes the
deck to the database, and returns the new deck's identifier. The deck is immediately
visible to both the web and SSH presenters, because all three read the same table.
