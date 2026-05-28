#!/bin/bash
set -e

# Start Go backend
/app/backend-go/trading-server &
GO_PID=$!

# Start Python strategy (client)
python3 /app/strategy-python/grpc/client.py &
PY_PID=$!

# Serve frontend static files with simple HTTP server (Python)
cd /app/frontend/dist && python3 -m http.server 5173 &
FE_PID=$!

# Wait for any process to exit
wait -n $GO_PID $PY_PID $FE_PID
