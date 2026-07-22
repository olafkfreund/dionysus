# Dionysus

![Dionysus Logo](logo.png)

**Dionysus** is a modern, self-hosted presentation platform built in Go (named after the ancient Greek god of theater and drama). It enables engineers and creators to author presentations in Markdown and deliver them across two distinct interfaces:

1. **Web Presenter**: A responsive, beautifully styled presentation engine powered by **Reveal.js**, featuring **Gruvbox Dark** & **Gruvbox Light** themes, live **Monaco Editor**, syntax-highlighted code blocks, and dynamic client-side **Mermaid.js** diagrams.
2. **Terminal Presenter**: A built-in **SSH server** allowing any terminal user to connect and navigate slide decks in real-time using an interactive TUI built with Charm CLI's **Wish**, **Bubble Tea**, and **Glamour**.

---

## Features

- **Built-in Model Context Protocol (MCP) Server**: Full JSON-RPC 2.0 MCP server for AI agents (Antigravity, Claude, Cursor) to list, create, view, update, and delete presentations programmatically over HTTP (`/mcp`).
- **Dedicated System Settings Page**: Manage MCP Server toggles, API Key generation, client JSON configuration snippets, and GitHub OAuth2 SSO integration settings inside the portal (`/settings`).
- **Gruvbox Dark & Light Themes**: Minimalist theme system with persistent theme switching and clean monochrome SVG iconography.
- **Monaco Markdown Editor**: Integrated live code editor with syntax highlighting, auto-completion, line numbers, and instant preview/save.
- **User Accounts & Management**: Native email/password authentication, user management portal, plus optional GitHub OAuth2 integration.
- **Dual-Engine Presentation**: View decks via HTTP web browser or interactively inside any terminal over SSH (`ssh -p 2222 host`).
- **Multimedia & Diagram Support**: Full support for interactive Mermaid diagrams, embedded HTML5 videos, responsive photos, and syntax-highlighted code blocks.
- **Git Synchronization & Imports**: Sync slide decks directly from GitHub/GitLab repositories or import PowerPoint (`.pptx`) and Google Slides presentations.
- **Docker & Cloud Ready**: Multi-stage `Dockerfile` and `docker-compose.yml` for local testing and zero-downtime cloud container deployments.
- **Pure Go & CGO-Free**: Built using modern CGO-free SQLite drivers for easy cross-compilation across all architectures.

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

### Running with Docker & Docker Compose

Deploy locally or in the cloud using Docker Compose:
```bash
docker-compose up -d
```
Or with `just`:
```bash
just docker-build
just docker-run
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
