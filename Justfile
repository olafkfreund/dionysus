# Justfile for Cloud-Slides development and lifecycle management

default:
    @just --list

# Build the project using Nix
build:
    nix build .#default

# Build Go binary locally
build-go:
    mkdir -p bin
    go build -o bin/cloud-slides ./cmd/cloud-slides/

# Run Go unit & integration test suite
test:
    go test -v ./...

# Run code analysis & syntax check
check-syntax:
    go vet ./...
    nix flake check

# Validate repository (runs tests and syntax check)
validate: test check-syntax

# Build Docker image
docker-build:
    docker build -t cloud-slides:latest .

# Run Docker container via docker-compose
docker-run:
    docker-compose up -d

# Stop Docker container via docker-compose
docker-stop:
    docker-compose down

# Start server in foreground
start: build-go
    ./bin/cloud-slides --http=:8080 --ssh=:2222 --db=data/cloud-slides.db

# Start server in background
start-bg: build-go
    ./scripts/server.sh start

# Stop background server
stop:
    ./scripts/server.sh stop

# Check server status
status:
    ./scripts/server.sh status

# Restart background server
restart: stop start-bg

# Clean up build artifacts and local state
clean:
    rm -rf bin result data .server.pid

