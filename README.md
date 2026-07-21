# 🌌 Cloud-Slides

Cloud-Slides is a self-hosted presentation server built in Go. It enables engineers and content creators to publish presentations written in Markdown, rendering them seamlessly across two completely different presentation interfaces:
1. **Web Presenter**: A responsive, beautifully designed slides viewer powered by **Reveal.js** with full support for syntax-highlighted code blocks and dynamic client-side **Mermaid.js** diagrams.
2. **Terminal Presenter**: A built-in **SSH server** that lets any SSH client connect and view the slides directly in their terminal using a premium TUI layout powered by Charm CLI's **Wish**, **Bubble Tea**, and **Glamour**.

---

## ✨ Features

- **Double-Engine Presentation**: Serve slides over HTTP (for browser views) and SSH (for terminal views).
- **Markdown-First**: Write slides using standard Markdown. Use `---` as slide separators.
- **Git Synchronization**: Connect slides to Git repositories (GitHub, GitLab, etc.). The server automatically clones and pulls updates in the background.
- **PowerPoint & Google Slides Import**: 
  - Upload PowerPoint `.pptx` files to convert them to clean Markdown.
  - Paste Google Slides links (published to web) to fetch and convert them instantly.
- **Modern Web Dashboard**: Configured with a glassmorphic dark-mode theme using modern typography (Outfit/Inter).
- **OAuth2 / SSO & Demo sign-in**: Ready-to-go GitHub OAuth integration, plus a staff demo sign-in for zero-config onboarding.
- **Pure Go (CGO-free)**: Uses CGO-free SQLite drivers, making it extremely lightweight and easy to build/cross-compile in any environment.
- **Nix & Devenv Support**: Fully declarative Nix dev environment (`devenv.nix`) and flake (`flake.nix`) for reproducible testing and installation.

---

## 🏗️ Architecture

```mermaid
graph TD
    ClientWeb[Web Browser] <-->|HTTP/WS| GoServer[Go Backend Server]
    ClientSSH[SSH Client / Terminal] <-->|SSH Protocol| GoServer
    
    subgraph GoServer [Go Backend Server]
        HTTPHandler[HTTP Server & API]
        SSHHandler[SSH Server / Wish / Bubble Tea]
        GitSync[Git Sync Service]
        PPTXImporter[PPTX & Google Slides Importer]
        DB[SQLite / In-Memory Database]
        Auth[OAuth2 / SSO Provider]
    end

    GitSync <-->|Clones/Pulls| Repos[Git Repositories (GitHub, GitLab)]
    PPTXImporter <-->|Parses| Uploads[Uploaded PPTX files / Google API]
    DB <-->|Stores| SQLite[(SQLite Database)]
```

---

## 🚀 Getting Started

### Prerequisites

Since Cloud-Slides is packaged with Nix, you can get a fully functional, reproducible development shell instantly.

### Running with Devenv (Recommended)

1. Enter the dev shell:
   ```bash
   devenv shell
   ```
2. Start the HTTP and SSH servers:
   ```bash
   run-server
   ```
3. Run the Go test suite:
   ```bash
   run-tests
   ```

### Building with Nix Flakes

To compile the service statically and produce a binary in `result/bin/cloud-slides`:
```bash
nix build
```

To run the server directly using Nix:
```bash
nix run . -- --http=:8080 --ssh=:2222
```

---

## ⚙️ Configuration & Usage

### Ports and Database

By default, the server runs with:
- **HTTP Web Server**: `:8080` (Dashboard is accessible at `http://localhost:8080`)
- **SSH Terminal Server**: `:2222` (SSH login at `ssh -p 2222 localhost`)
- **SQLite Database**: `data/cloud-slides.db`

You can customize these via CLI flags:
```bash
nix run . -- --http=:3000 --ssh=:2220 --db=/var/lib/cloud-slides.db
```

### GitHub OAuth Setup

To enable GitHub login, expose the following environment variables:
```bash
export GITHUB_CLIENT_ID="your-client-id"
export GITHUB_CLIENT_SECRET="your-client-secret"
export GITHUB_REDIRECT_URL="http://localhost:8080/auth/github/callback"
```
If these are not set, you can still sign in using the **Staff Demo Sign-in** button.

### How to Write Slides (Markdown Guide)

Simply separate slides with `---` on a new line:
```markdown
# Cloud-Slides

Welcome to the future of presentation engines.

---

## Tech Stack

- **Go** (Backend & SSH Server)
- **Reveal.js** (Web Client)
- **Charm CLI** (TUI SSH Client)

---

## Mermaid Support

```mermaid
graph LR
    A[Write Markdown] --> B[Present on Web]
    A --> C[Present in Terminal]
```
```

---

## 🧪 Running Tests

Ensure all tests pass before making production deployments:
```bash
go test -v ./...
```
