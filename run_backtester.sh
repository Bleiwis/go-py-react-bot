#!/bin/bash

# Exit on first error for setup steps
set -e

# Target ports to release if occupied
PORTS=(50051 8080)

echo "🔍 Checking for occupied ports: ${PORTS[*]}..."
for port in "${PORTS[@]}"; do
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

# Build frontend assets for embedded dashboard served by test harness
echo "📦 Building React frontend for backtest dashboard..."
cd frontend
if [ ! -d "node_modules" ]; then
    echo "   Installing npm dependencies..."
    npm install --quiet
fi
npm run build --quiet
cd ..

# Parameters with defaults
SYMBOL=${SYMBOL:-AVNTUSDT}
DATA_FILE=${DATA_FILE:-../historicals/extracted/2026-05-26_AVNTUSDT_ob200.data}

# Disable immediate exit so processes can run and be cleaned up
set +e

# Launch Python client strategy first (it will wait/retry for Go server)
echo "🐍 Starting Python Client backtester for symbol $SYMBOL in background..."
source venv/bin/activate
# Run Python in background, inheriting stdout/stderr
env SYMBOL="$SYMBOL" BACKTEST_SUMMARY_URL="http://localhost:8080/api/backtest/summary" python3 strategy-python/test_integration_client.py &
PY_PID=$!

# Register cleanup handler for graceful termination
cleanup() {
    echo -e "\n🛑 Stopping all processes..."
    if kill -0 "$PY_PID" 2>/dev/null; then
        echo "   Stopping Python client (PID: $PY_PID)..."
        kill "$PY_PID" 2>/dev/null || true
    fi
    exit 0
}
trap cleanup INT TERM

# Sleep slightly to let Python start and print wait messages
sleep 1.5

# Launch Go backend in foreground
echo "🚀 Starting Go backend backtester for file $DATA_FILE..."
echo "🌐 Backtest Dashboard: http://localhost:8080"
cd backend-go
go run test_harness/main.go --mode=backtest --file="$DATA_FILE"
GO_EXIT_CODE=$?
cd ..

# Wait for Python client to finish writing report and exit
wait "$PY_PID"
PY_EXIT_CODE=$?

echo "============================================================"
echo "🏁 Backtest Finished. Go Code: $GO_EXIT_CODE, Python Code: $PY_EXIT_CODE"
echo "============================================================"
