#!/usr/bin/env bash
set -e

DATA_DIR="data"
PID_FILE=".server.pid"
LOG_FILE="$DATA_DIR/server.log"
BIN_FILE="bin/cloud-slides"

mkdir -p "$DATA_DIR"

start_bg() {
    if [ -f "$PID_FILE" ] && kill -0 "$(cat "$PID_FILE")" 2>/dev/null; then
        echo "Server is already running (PID: $(cat "$PID_FILE"))"
        exit 0
    fi

    echo "Starting Cloud-Slides server in background..."
    nohup "./$BIN_FILE" --http=:8080 --ssh=:2222 --db="$DATA_DIR/cloud-slides.db" > "$LOG_FILE" 2>&1 &
    PID=$!
    echo "$PID" > "$PID_FILE"
    echo "Server started with PID $PID. Logs at $LOG_FILE"
}

stop() {
    if [ -f "$PID_FILE" ]; then
        PID=$(cat "$PID_FILE")
        if kill -0 "$PID" 2>/dev/null; then
            kill "$PID" 2>/dev/null || true
            echo "Stopped server process $PID"
        fi
        rm -f "$PID_FILE"
    else
        pkill -f "cloud-slides --http" || echo "No running cloud-slides process found"
    fi
}

status() {
    if [ -f "$PID_FILE" ] && kill -0 "$(cat "$PID_FILE")" 2>/dev/null; then
        echo "Server is RUNNING (PID: $(cat "$PID_FILE"))"
    else
        echo "Server is NOT running"
    fi

    echo "Testing HTTP endpoint (port 8080)..."
    if curl -s -o /dev/null -w "HTTP status: %{http_code}\n" http://localhost:8080/login 2>/dev/null; then
        :
    else
        echo "HTTP port 8080 unreachable"
    fi

    echo "Testing SSH port (port 2222)..."
    if nc -z -w 2 localhost 2222 2>/dev/null; then
        echo "SSH port 2222 open"
    else
        echo "SSH port 2222 closed"
    fi
}

case "$1" in
    start)
        start_bg
        ;;
    stop)
        stop
        ;;
    status)
        status
        ;;
    *)
        echo "Usage: $0 {start|stop|status}"
        exit 1
        ;;
esac
