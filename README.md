# Dionysus

![Dionysus Logo](logo.png)

[![CI](https://github.com/olafkfreund/dionysus/actions/workflows/ci.yml/badge.svg)](https://github.com/olafkfreund/dionysus/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/olafkfreund/dionysus?sort=semver)](https://github.com/olafkfreund/dionysus/releases)
[![Container](https://img.shields.io/badge/ghcr.io-olafkfreund%2Fdionysus-blue?logo=docker)](https://github.com/olafkfreund/dionysus/pkgs/container/dionysus)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

> **v1.0** — production-ready: web + terminal presenters, a built-in MCP server, an
> in-portal AI chat (Ollama / OpenAI / Gemini) that drives the tools, and voice.

**Dionysus** is a modern, self-hosted presentation platform built in Go (named after the ancient Greek god of theater and drama). It enables engineers and creators to author presentations in Markdown and deliver them across two distinct interfaces:

1. **Web Presenter**: A responsive, beautifully styled presentation engine powered by **Reveal.js**, featuring **Gruvbox Dark** & **Gruvbox Light** themes, live **Monaco Editor**, syntax-highlighted code blocks, and dynamic client-side **Mermaid.js** diagrams.
2. **Terminal Presenter**: A built-in **SSH server** allowing any terminal user to connect and navigate slide decks in real-time using an interactive TUI built with Charm CLI's **Wish**, **Bubble Tea**, and **Glamour**.

---

## Features

- **Built-in Model Context Protocol (MCP) Server**: Full JSON-RPC 2.0 MCP server for AI agents (Claude, Cursor, and any MCP client) to list, create, view, update, and delete presentations programmatically over HTTP (`/mcp`).
- **WebMCP browser-agent integration**: The dashboard registers the deck tools with the browser's AI agent via the WebMCP API (`navigator.modelContext`), so an in-browser agent can drive Dionysus directly.
- **In-portal AI chat with a provider selector**: Talk to a chosen LLM — **Ollama** (local), any **OpenAI-compatible** endpoint, or **Gemini** — and it reads, creates, and edits decks through the MCP tools. A server-side proxy holds any API keys; they are never exposed to the browser.
- **Voice**: Talk to the chat and hear replies, using the browser's native Web Speech API (dictation + a clear natural voice). No dependencies, no keys.
- **Dual-Engine Presentation**: View decks via HTTP web browser or interactively inside any terminal over SSH (`ssh -p 2222 host`).
- **Images over SSH**: The terminal presenter renders pictures as real pixels on Kitty/iTerm2/Ghostty and as truecolor half-blocks on any other terminal — dependency-free.
- **Multimedia & Diagram Support**: Interactive Mermaid diagrams (centered, scrollable slides), embedded HTML5 videos, responsive photos, and syntax-highlighted code blocks.
- **Git Synchronization & Imports**: Sync decks from GitHub/GitLab repos, or import PowerPoint (`.pptx`, **including embedded pictures and icons**) and Google Slides.
- **Gruvbox Dark & Light Themes** and an integrated **Monaco Markdown editor**.
- **User Accounts**: Native email/password auth, a user-management portal, and optional GitHub OAuth2 SSO — all configurable at `/settings`.
- **Docker & Cloud Ready**: Multi-arch image on GHCR, multi-stage `Dockerfile`, `docker-compose.yml`, and a Nix flake.
- **Pure Go & CGO-Free**: CGO-free SQLite for a single static binary that cross-compiles to any architecture.

---

## Architecture

```mermaid
graph TD
    ClientWeb[Web Browser / Monaco Editor] <-->|HTTP API / Web View| GoServer[Dionysus Server]
    ClientSSH[SSH Client / Terminal TUI] <-->|SSH Protocol| GoServer
    AIAgent[AI Agent: Antigravity / Claude / Cursor] <-->|MCP JSON-RPC 2.0 /mcp| GoServer
    
    subgraph GoServer [Dionysus Server]
        HTTPHandler[HTTP Server, Monaco API & Auth]
        MCPServer[Built-in MCP Server Engine]
        SSHHandler[SSH Server / Wish / Bubble Tea]
        GitSync[Git Repository Sync Engine]
        Importer[PPTX & Google Slides Importer]
        DB[CGO-Free SQLite Database]
    end

    GitSync <-->|Clones / Auto-Pulls| Repos[Git Repositories]
    Importer <-->|Parses| Uploads[Uploaded PPTX & Google Slides]
    DB <-->|Stores Users, Settings & Decks| SQLite[(SQLite Database)]
```

---

## Quick Start

### Running locally with Go / Just

1. Build and run locally:
   ```bash
   just start
   ```
   Or start in background:
   ```bash
   just start-bg
   ```

2. Access the portal:
   - **Web Dashboard**: `http://localhost:8080`
   - **SSH Terminal Presenter**: `ssh -p 2222 localhost`

### Running with Docker

Pull the pre-built multi-arch image from GitHub Container Registry:
```bash
docker run -d \
  -p 8080:8080 -p 2222:2222 \
  -v dionysus_data:/app/data \
  ghcr.io/olafkfreund/dionysus:1.0
```
The `/app/data` volume holds the SQLite database, the SSH host key, and cloned
repos — persist it. Set `GITHUB_CLIENT_ID`/`GITHUB_CLIENT_SECRET` to enable OAuth.

Or use Docker Compose (builds locally):
```bash
docker-compose up -d      # or: just docker-run
```

---

## Testing & Verification

Run the full Go test suite and syntax verification:
```bash
just validate
```
Or directly via Go:
```bash
go test -v ./...
```
