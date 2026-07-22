# Multi-stage Dockerfile for Cloud-Slides
# Stage 1: Build binary using Golang
FROM golang:1.24-alpine AS builder

WORKDIR /app

# Install git and ca-certificates
RUN apk add --no-cache git ca-certificates

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build statically compiled binary without CGO
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /app/bin/cloud-slides ./cmd/cloud-slides

# Stage 2: Minimal runtime image
FROM alpine:latest

RUN apk add --no-cache ca-certificates tzdata openssh-client

WORKDIR /app

# Copy binary from builder
COPY --from=builder /app/bin/cloud-slides /app/cloud-slides

# Create data directory for SQLite DB and SSH key persistence
RUN mkdir -p /app/data

# Expose HTTP (8080) and SSH (2222) ports
EXPOSE 8080 2222

# Mount persistent data directory
VOLUME ["/app/data"]

# Run server
ENTRYPOINT ["/app/cloud-slides"]
CMD ["--http=:8080", "--ssh=:2222", "--db=/app/data/cloud-slides.db", "--data-dir=/app/data"]
