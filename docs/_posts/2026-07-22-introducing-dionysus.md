---
layout: post
title: "Introducing Dionysus: presentations as plain text, delivered anywhere"
date: 2026-07-22
author: olafkfreund
description: Why Dionysus exists, what it is, and the reasoning behind treating a presentation as Markdown in Git rather than a binary file in a slide application.
---

Dionysus is a self-hosted presentation platform written in Go. You author decks in
Markdown, and it delivers them two ways: a polished web presenter in the browser,
and a terminal presenter you reach over SSH. It has a built-in server that lets AI
agents create and edit decks directly. This first post explains what it is and,
more importantly, why it is built the way it is.

## The problem

Making slides usually means opening a desktop application and saving a binary file.
That file has three properties that cause friction for anyone who works in code:

- **It does not diff.** You cannot see what changed between two versions in a code
  review. A one-word fix and a full rewrite look identical in version control.
- **It does not travel.** The file is coupled to the application that made it, and
  often to a particular version of it. Sharing means exporting, and exporting loses
  fidelity.
- **It does not live next to code.** Architecture talks, runbooks, and design
  reviews are about a codebase, but the slides for them sit in a separate tool, out
  of sync the moment the code moves on.

The usual escape hatch is a plain-text tool. Those fix portability but rarely produce
something an audience enjoys looking at, and almost none of them work over a raw
terminal, which is exactly where engineers often are.

## The idea

Dionysus separates what a presentation *is* from how it is *delivered*.

The source of truth is Markdown, kept in Git. Delivery is a rendering concern. The
same Markdown file drives:

- a **web presenter** built on Reveal.js, with Gruvbox Dark and Light themes,
  syntax-highlighted code, client-side Mermaid diagrams, and embedded video; and
- a **terminal presenter** served over SSH, rendered with the Charm toolkit, so
  anyone with an SSH client can watch a deck without a browser.

Because the content is Markdown and the control surface is a standard protocol, a
third audience becomes possible: software. Dionysus ships a Model Context Protocol
(MCP) server, so an AI agent can list, create, view, update, and delete decks over
JSON-RPC. Authoring a slide deck becomes something you can ask an agent to do.

## What is inside

Dionysus is a single process that runs four things against one shared database:

1. **An HTTP server** for the web presenter, the Monaco Markdown editor, the
   dashboard, accounts, and the settings page.
2. **An SSH server** that renders decks as an interactive terminal UI.
3. **A background Git sync loop** that clones and pulls repositories and keeps a
   deck in sync with a file on a branch.
4. **The MCP server**, exposed over HTTP for AI agents.

The database is SQLite through a CGO-free driver. That single choice means the whole
thing compiles to one static binary with no system dependencies, which in turn makes
the container image and the cross-compilation story trivial.

## Why these choices

Every significant decision is written down, with the alternatives that were
considered and the reason each was rejected, in the
[design decisions]({{ '/docs/decisions/' | relative_url }}) document. A few of the
load-bearing ones:

- **Go, one binary.** Presentation infrastructure should be boring to deploy. A
  static binary with an embedded database has no runtime to install and no services
  to wire up.
- **CGO-free SQLite.** Keeping CGO disabled is what preserves the "one static
  binary, runs anywhere" property. A CGO SQLite driver would trade that away for a
  marginal performance gain this workload does not need.
- **Markdown, not a database schema, as the format.** Decks are text. They diff,
  they review, and they can be edited by a person in an editor or by an agent over
  MCP without either side knowing about the other.
- **SSH as a first-class presenter.** Delivering over SSH costs one more renderer
  and reaches every terminal on the network with zero client install.

## Where to go next

- [Documentation]({{ '/docs/' | relative_url }}) - the full index.
- [Architecture]({{ '/docs/architecture/' | relative_url }}) - how the pieces fit together.
- [Design decisions]({{ '/docs/decisions/' | relative_url }}) - what was chosen and why.
- [What it solves]({{ '/docs/what-it-solves/' | relative_url }}) - the problems, concretely.
- [Source on GitHub]({{ site.repo }}).
