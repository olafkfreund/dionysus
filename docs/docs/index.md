---
layout: default
title: Documentation
description: Documentation index for Dionysus - architecture, design decisions, and the problems it solves.
permalink: /docs/
---

# Documentation

Everything about how Dionysus is built and why. Start with whichever question you have.

## Guides

- **[Architecture]({{ '/docs/architecture/' | relative_url }})** - the four subsystems,
  how they share state, the data model, request flows, and the runtime footprint.
- **[Design decisions]({{ '/docs/decisions/' | relative_url }})** - each significant
  choice, the alternatives considered, and why the alternative lost.
- **[What it solves]({{ '/docs/what-it-solves/' | relative_url }})** - the concrete
  problems Dionysus addresses, and who has them.

## Quick reference

Configuration flags (see `cmd/cloud-slides/main.go`):

```
--http      HTTP listen address           (default :8080)
--ssh       SSH listen address            (default :2222)
--db        Path to the SQLite database    (default data/cloud-slides.db)
--data-dir  Directory for the database,
            the SSH host key, and cloned
            Git repositories               (default data)
```

Running locally, with the `just` task runner:

```
just start        # build the binary and run it in the foreground
just start-bg     # run it in the background
just test         # go test ./...
just validate     # tests plus go vet and nix flake check
just docker-run   # bring it up with docker-compose
```

Endpoints:

- Web dashboard: `http://localhost:8080`
- Terminal presenter: `ssh -p 2222 localhost`
- MCP server: `POST http://localhost:8080/mcp`

## A note on names

The product is **Dionysus**. The Go module, the binary, and the container image are
all named `cloud-slides`. They refer to the same thing; the branding was applied
after the module path was set, and the module path was left unchanged to avoid
churn. See the [design decisions]({{ '/docs/decisions/' | relative_url }}) for the
reasoning.
