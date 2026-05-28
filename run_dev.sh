#!/bin/bash

# Exit on first error for setup steps
set -e

# Target ports to release
PORTS=(8080 50051 8091 5173)

echo "🔍 Checking for occupied ports: ${PORTS[*]}..."
for port in "${PORTS[@]}"; do
    # Find PIDs using lsof
    pids=$(lsof -t -i :"$port" 2>/dev/null || true)
    if [ -n "$pids" ]; then
        echo "⚠️  Port $port is occupied by PID(s):"
        echo "$pids"
        for pid in $pids; do
            echo "   Killing PID $pid..."
            kill -9 "$pid" 2>/dev/null || true
        done
    fi
done

# Install frontend dependencies and compile static assets
echo "📦 Building React frontend..."
cd frontend
if [ ! -d "node_modules" ]; then
    echo "   Installing npm dependencies..."
    npm install --quiet
fi
npm run build --quiet
cd ..

# Disable immediate exit for service loops
set +e

# Launch Go backend
REPLAY_SPEEDUP="${REPLAY_SPEEDUP:-1000}"
TRAILING_OFFSET_PCT="${TRAILING_OFFSET_PCT:-0.5}"
TRAILING_MAKER_FEE_PCT="${TRAILING_MAKER_FEE_PCT:-0.10}"
TRAILING_TAKER_FEE_PCT="${TRAILING_TAKER_FEE_PCT:-0.10}"
TRAILING_MIN_NET_PROFIT_PCT="${TRAILING_MIN_NET_PROFIT_PCT:-0.05}"
TRAILING_RETRACE_CONFIRM_TICKS="${TRAILING_RETRACE_CONFIRM_TICKS:-2}"
echo "🚀 Starting Go backend (DRY_RUN=true, REPLAY_SPEEDUP=${REPLAY_SPEEDUP}x, TRAILING_OFFSET_PCT=${TRAILING_OFFSET_PCT}%, MAKER_FEE=${TRAILING_MAKER_FEE_PCT}%, TAKER_FEE=${TRAILING_TAKER_FEE_PCT}%, MIN_NET=${TRAILING_MIN_NET_PROFIT_PCT}%, RETRACE_TICKS=${TRAILING_RETRACE_CONFIRM_TICKS})..."
cd backend-go
env DRY_RUN=true REPLAY_SPEEDUP="$REPLAY_SPEEDUP" TRAILING_OFFSET_PCT="$TRAILING_OFFSET_PCT" TRAILING_MAKER_FEE_PCT="$TRAILING_MAKER_FEE_PCT" TRAILING_TAKER_FEE_PCT="$TRAILING_TAKER_FEE_PCT" TRAILING_MIN_NET_PROFIT_PCT="$TRAILING_MIN_NET_PROFIT_PCT" TRAILING_RETRACE_CONFIRM_TICKS="$TRAILING_RETRACE_CONFIRM_TICKS" go run main.go > ../go_backend.log 2>&1 &
GO_PID=$!
cd ..

# Launch Python client strategy
echo "🐍 Starting Python Client strategy (SYMBOL=AVNTUSDT)..."
source venv/bin/activate
ENTRY_OFFSET_PCT="${ENTRY_OFFSET_PCT:-0.10}"
env PYTHONUNBUFFERED=1 SYMBOL=AVNTUSDT ENTRY_OFFSET_PCT="$ENTRY_OFFSET_PCT" python3 strategy-python/grpc/client.py > python_client.log 2>&1 &
PY_PID=$!

# Register cleanup handler for graceful termination
cleanup() {
    echo -e "\n🛑 Stopping all background services..."
    if kill -0 "$GO_PID" 2>/dev/null; then
        echo "   Stopping Go backend (PID: $GO_PID)..."
        kill "$GO_PID" 2>/dev/null || true
    fi
    if kill -0 "$PY_PID" 2>/dev/null; then
        echo "   Stopping Python client (PID: $PY_PID)..."
        kill "$PY_PID" 2>/dev/null || true
    fi
    echo "✅ Dev cleanup complete."
    exit 0
}

trap cleanup INT TERM

echo "============================================================"
echo "🎉 Go-Py-React Trading Bot Dev Environment Active!"
echo "   - Web Dashboard: http://localhost:8080"
echo "   - Go Backend PID: $GO_PID (Logs: go_backend.log)"
echo "   - Python Strategy PID: $PY_PID (Logs: python_client.log)"
echo "============================================================"
echo "Press Ctrl+C to terminate all services."

# Wait for background processes to keep shell alive
wait "$GO_PID" "$PY_PID"
