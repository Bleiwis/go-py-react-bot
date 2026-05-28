# Multi-app Dockerfile: Go backend, Python strategy, React frontend
FROM python:3.11-slim AS python-base
WORKDIR /app

# --- Install system dependencies ---
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential curl git ca-certificates \
    golang nodejs npm && \
    rm -rf /var/lib/apt/lists/*

# --- Backend Go ---
COPY backend-go ./backend-go
WORKDIR /app/backend-go
RUN go mod download && go build -o trading-server main.go

# --- Python strategy ---
WORKDIR /app/strategy-python
COPY strategy-python/requirements.txt ./
RUN pip install --upgrade pip && pip install -r requirements.txt
COPY strategy-python .

# --- Frontend build ---
WORKDIR /app/frontend
COPY frontend/package.json frontend/package-lock.json* ./
RUN npm install
COPY frontend .
RUN npm run build

# --- Final stage ---
FROM python:3.11-slim
WORKDIR /app

# System deps for Go and Node
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates && rm -rf /var/lib/apt/lists/*

# Copy built Go binary
COPY --from=python-base /app/backend-go/trading-server /app/backend-go/trading-server
COPY --from=python-base /app/backend-go /app/backend-go

# Copy Python code
COPY --from=python-base /app/strategy-python /app/strategy-python

# Copy frontend static build
COPY --from=python-base /app/frontend/dist /app/frontend/dist

# Entrypoint script
COPY docker/entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

EXPOSE 8080 50051 5173
ENTRYPOINT ["/entrypoint.sh"]
