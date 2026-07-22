# Multi-stage Dockerfile for Dionysus (module/binary: cloud-slides)
# Stage 1: build the static, CGO-free binary. --platform=$BUILDPLATFORM +
# GOOS/GOARCH cross-compiles natively for each target (no QEMU emulation needed).
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

RUN apk add --no-cache ca-certificates

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -ldflags="-s -w" -o /app/bin/cloud-slides ./cmd/cloud-slides

# Stage 2: minimal runtime image.
FROM alpine:latest

# git is required at runtime: the sync loop shells out to `git clone`/`git pull`.
RUN apk add --no-cache ca-certificates tzdata openssh-client git

WORKDIR /app

COPY --from=builder /app/bin/cloud-slides /app/cloud-slides

# Data directory for the SQLite DB, SSH host key, and cloned repos.
RUN mkdir -p /app/data

EXPOSE 8080 2222
VOLUME ["/app/data"]

ENTRYPOINT ["/app/cloud-slides"]
CMD ["--http=:8080", "--ssh=:2222", "--db=/app/data/cloud-slides.db", "--data-dir=/app/data"]
