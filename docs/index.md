---
layout: default
title: Home
description: Dionysus is a self-hosted Go presentation platform. Author in Markdown, present over the web or over SSH, and drive it with AI agents through a built-in MCP server.
---

<div class="hero" markdown="1">

# Dionysus

<p class="tagline">A self-hosted presentation platform. Author in Markdown, present over the web or in the terminal.</p>

</div>

Dionysus is a single Go binary that turns Markdown into presentations and delivers
them two ways: a responsive **web presenter** built on Reveal.js, and a **terminal
presenter** you reach over SSH. It ships with a built-in **Model Context Protocol
(MCP) server**, so AI agents can create and edit decks programmatically. It is
CGO-free, so it cross-compiles to a static binary and runs anywhere.

<div class="cta" markdown="1">
[Read the documentation]({{ '/docs/' | relative_url }})
[Read the first blog post]({{ '/blog/' | relative_url }})
[View the source]({{ site.repo }})
</div>

## What it does

- **Markdown decks.** Write slides in plain Markdown, separated by `---`. No proprietary format.
- **Two presenters, one source.** View a deck in the browser, or run `ssh -p 2222 host` and navigate it in a terminal TUI — with images rendered as real pixels or truecolor blocks.
- **Built-in MCP server.** AI agents (Claude, Cursor, and other MCP clients) can list, create, view, update, and delete decks over JSON-RPC 2.0 at `/mcp`.
- **WebMCP.** The dashboard registers the tools with the browser's own AI agent via `navigator.modelContext`.
- **In-portal AI chat.** Talk to a chosen model — Ollama (local), any OpenAI-compatible endpoint, or Gemini — and it drives the tools. Keys stay server-side.
- **Voice.** Speak to the chat and hear replies via the browser's native Web Speech API.
- **Git sync and imports.** Keep a deck in sync with a repo, or import PowerPoint (`.pptx`, with embedded pictures and icons) and Google Slides.
- **Accounts.** Email and password authentication, optional GitHub OAuth2, and a user management portal.
- **CGO-free.** A statically linked SQLite driver means one portable binary and trivial containers.

## Why it exists

Presentation tooling forces a choice between polish and portability. Slide
applications produce opaque binary files that do not diff, do not review well, and
do not live comfortably next to code. Plain-text tools are portable but rarely
deliver something an audience wants to look at, and almost never work over a raw
terminal.

Dionysus keeps the source as Markdown in Git, and treats delivery as a rendering
concern rather than a storage format. The same file drives a polished browser deck
and a terminal deck. Because the content is Markdown and the control surface is an
MCP server, an AI agent can author and revise a deck the same way a person does.

The full reasoning behind each of these choices is written down in the
[design decisions]({{ '/docs/decisions/' | relative_url }}) and
[what it solves]({{ '/docs/what-it-solves/' | relative_url }}) documents.
