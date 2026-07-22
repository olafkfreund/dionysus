---
layout: default
title: Design decisions
description: Every significant design decision in Dionysus, the alternatives considered, and why each alternative was rejected.
permalink: /docs/decisions/
---

# Design decisions

Each decision below is stated as the choice, the alternatives that were considered,
and the reason the alternatives lost. The goal is that a future maintainer can see
not just what was built, but why the obvious other options were not.

## Go as the implementation language

**Chosen:** Go, compiled to a single binary.

**Alternatives:** A dynamic-language web app (for example Ruby or Python) with a
separate runtime and dependency install; a Node.js service.

**Why Go won:** Presentation infrastructure should be boring to deploy. Go produces
one static binary with no interpreter to install and no dependency tree to resolve
on the target host. Its standard library covers the HTTP server outright, and its
concurrency model makes running four subsystems in one process straightforward. A
dynamic runtime would have added an install and version-management burden that buys
nothing for this workload.

## CGO-free SQLite

**Chosen:** `modernc.org/sqlite`, a pure-Go SQLite driver, with CGO disabled.

**Alternatives:** `mattn/go-sqlite3` (the CGO SQLite binding); an external database
server such as PostgreSQL.

**Why the pure-Go driver won:** Keeping `CGO_ENABLED=0` is precisely what preserves
the "one static binary, cross-compiles anywhere" property. The CGO driver is faster,
but it reintroduces a C toolchain requirement and platform-specific builds. For a
single-node self-hosted tool the performance difference is irrelevant and the
portability is the whole point. An external database server would defeat the
single-binary goal entirely and add an operational component to run and back up.

## Markdown as the source format

**Chosen:** Plain Markdown, slides separated by `---`, stored as text.

**Alternatives:** A structured slide model in the database; a bespoke deck format.

**Why Markdown won:** Text diffs, reviews, and merges. It can be authored by a person
in an editor and by an AI agent over MCP without either needing to understand a
schema. Everything else - imports, Git sync, both presenters - normalizes to this
one format, so there is a single representation to reason about. A structured model
would have been more expressive and far less portable, and would have made the MCP
and Git integrations meaningfully harder.

## Two presenters from one source: web and SSH

**Chosen:** A Reveal.js web presenter and a terminal presenter over SSH, both
rendering the same Markdown.

**Alternatives:** Web only; a downloadable export instead of a live terminal view.

**Why both:** Delivery is treated as a rendering concern, not a storage format, so
adding a second renderer costs one more presenter and no change to the content
model. SSH reaches every terminal on a network with zero client installation, which
is valuable for an audience of engineers. The cost is maintaining a second renderer;
the benefit is a delivery channel nothing else in this space offers as a first-class
feature.

## Charm toolkit for the terminal UI

**Chosen:** Wish, Bubble Tea, and Glamour.

**Alternatives:** A hand-rolled terminal renderer; a read-only pager.

**Why Charm won:** Wish provides the SSH server, Bubble Tea provides a proven
interactive model, and Glamour renders Markdown in the terminal directly. Together
they turn "present a deck over SSH" into composition rather than construction.
Building an interactive terminal renderer by hand would have been a large amount of
undifferentiated work.

## A built-in MCP server

**Chosen:** A JSON-RPC 2.0 Model Context Protocol server at `/mcp`, in its own
package.

**Alternatives:** A conventional REST API only; no programmatic authoring surface.

**Why MCP won:** Because decks are Markdown, an agent can author them as naturally as
a person. MCP is the emerging standard interface for that, so implementing it means
Dionysus works with existing MCP clients rather than requiring each one to learn a
bespoke API. The REST API still exists for the web frontend; MCP is the agent-facing
surface layered on the same database operations.

## Git synchronization by shelling out to `git`

**Chosen:** The Git sync loop runs the `git` command-line tool via the operating
system.

**Alternatives:** A pure-Go Git library such as `go-git`.

**Why shelling out won:** The `git` binary is authoritative, handles every auth
method and edge case correctly, and needs no code to maintain. The cost is one
runtime dependency on the host, which the container image installs. A Go Git library
would remove that dependency but reimplement behavior the real client already gets
right, and would need ongoing maintenance to keep up. This is a deliberate,
documented shortcut.

## Runtime configuration in the database

**Chosen:** A `settings` table, editable from the web UI, for things like MCP
enablement, the MCP API key, and OAuth credentials.

**Alternatives:** Configuration only through environment variables and flags.

**Why the settings table won:** It lets an operator enable the MCP server, rotate its
API key, or connect GitHub OAuth without restarting the process or editing
environment. Environment variables are still honored for initial OAuth setup, so the
two coexist; the database simply makes the same settings adjustable at runtime.

## Embedded frontend

**Chosen:** HTML and JavaScript templates embedded in the Go binary.

**Alternatives:** A separate static asset directory; a separate frontend build
pipeline with a bundler.

**Why embedding won:** It keeps the "one binary, nothing else to ship" property
intact - there are no files to place next to the executable and no asset paths to
get wrong in a container. The cost is that the templates live as strings in Go
source; for the current size that is an acceptable trade against a whole frontend
build step.

## In-memory sessions

**Chosen:** Sessions held in an in-memory map guarded by a read/write mutex, keyed by
a cookie token.

**Alternatives:** Sessions persisted in the database or an external store such as
Redis.

**Why in-memory won:** For a single-node deployment it is the simplest thing that
works, with no store to run or schema to maintain. The trade is that a restart signs
everyone out and it does not survive horizontal scaling - both acceptable for a
self-hosted, single-node tool. The mutex is not optional: the map is read and written
from concurrent HTTP handlers, so it is guarded to keep those accesses safe.

## The name: Dionysus versus cloud-slides

**Chosen:** Brand the product **Dionysus** in the interface and documentation, while
leaving the Go module, binary, and image named `cloud-slides`.

**Alternatives:** Rename the module and binary to match the brand.

**Why the split was accepted:** The module path was set before the product was named,
and renaming a Go module path ripples through import paths, the binary, the container
image, and any references. The user-facing name is what matters for the audience; the
internal name is a stable identifier. The mismatch is documented so it reads as a
deliberate choice rather than an oversight.
