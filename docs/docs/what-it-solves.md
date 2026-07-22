---
layout: default
title: What it solves
description: The concrete problems Dionysus addresses - version-controllable decks, terminal-native delivery, agent authoring, and self-hosting - and who has them.
permalink: /docs/what-it-solves/
---

# What it solves

This document states the problems Dionysus addresses concretely, and who has each
one. If none of these describe you, Dionysus is probably not the right tool, and
that is a useful thing to know early.

## Presentations that cannot be version controlled

**The problem.** Slides made in a desktop application are binary files. They do not
produce a readable diff, so a reviewer cannot see what changed between two versions.
They do not merge, so two people cannot edit a deck in parallel without one
overwriting the other. They drift out of sync with the code or design they describe,
because they live in a different tool with a different lifecycle.

**How Dionysus addresses it.** Decks are Markdown in Git. A change to a deck is a
normal commit with a normal diff. Decks can live in the same repository as the code
they document and move through the same review process. The presentation is text
first and a rendered artifact second.

**Who has it.** Engineering teams whose talks, design reviews, and runbooks are about
a codebase and should evolve with it.

## Delivering to a terminal audience

**The problem.** Sometimes the audience is at a terminal - over SSH into a server,
in an environment without a browser, or simply preferring the terminal. Conventional
presentation tools have no answer here beyond exporting a file and hoping the other
side can open it.

**How Dionysus addresses it.** The terminal presenter is a first-class delivery
channel. Anyone with an SSH client runs `ssh -p 2222 host` and pages through the deck
interactively, with the same Markdown that drives the web version. There is nothing
to install on the viewer's side.

**Who has it.** Infrastructure and platform engineers, and anyone presenting into or
from environments where a browser is inconvenient or unavailable.

## Authoring decks with AI agents

**The problem.** AI agents are increasingly used to draft and revise written
material, but presentation tools expose no interface an agent can drive. Producing
slides with an agent means generating text and then a human manually assembling it in
a separate application.

**How Dionysus addresses it.** The built-in MCP server gives agents a standard set of
tools to list, create, view, update, and delete decks directly. Because the format is
Markdown, an agent writes a deck the same way it writes any other document, and the
result is immediately live in both presenters. Any MCP-capable client can drive it
without bespoke integration.

**Who has it.** People building AI-assisted authoring workflows, and anyone who wants
to ask an agent to draft or edit a deck end to end.

## Reusing existing slide content

**The problem.** Moving to a text-based workflow usually means abandoning the slides
you already have, or retyping them.

**How Dionysus addresses it.** The importer converts PowerPoint files and Google
Slides presentations into Markdown decks, so existing material becomes a starting
point rather than a loss. Once imported, content is text and follows the same
version-controlled workflow as everything else.

**Who has it.** Anyone migrating an existing body of presentations into a
plain-text, version-controlled workflow.

## Owning your presentation infrastructure

**The problem.** Hosted presentation services put your content on someone else's
servers, behind their terms, availability, and pricing. For internal, sensitive, or
long-lived material that is a real constraint.

**How Dionysus addresses it.** It is self-hosted and free of external runtime
dependencies. One static binary, an embedded database, and an optional container
image mean it runs on your own hardware with nothing phoning home. The CGO-free build
makes it portable across architectures without a special toolchain.

**Who has it.** Teams and individuals who need their presentation content to stay on
infrastructure they control.

## Where Dionysus is not the right fit

Being honest about the boundaries is part of documenting the choices:

- **Heavy visual design.** If a deck needs pixel-level layout, custom animations, and
  precise graphic control, a dedicated design tool will serve better. Dionysus
  optimizes for content that is text first.
- **Large multi-tenant deployments.** Sessions are in memory and the database is
  single-node SQLite. Dionysus is built for a single self-hosted node, not for
  horizontal scaling behind a load balancer.
- **Non-technical authors who will not touch Markdown.** The whole model rests on
  Markdown as the source. For an audience that wants a purely visual editor with no
  text underneath, the fit is poor.

These boundaries follow directly from the [design decisions]({{ '/docs/decisions/' | relative_url }});
they are the cost side of the trades made there.
