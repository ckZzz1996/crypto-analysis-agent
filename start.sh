#!/usr/bin/env zsh
set -e

PROJECT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$PROJECT_DIR"

LOG_FILE="/tmp/crypto-agent.log"
PID_FILE="/tmp/crypto-agent.pid"
PORT=8080

# ── 停掉旧进程 ────────────────────────────────────────────
if [ -f "$PID_FILE" ]; then
  OLD_PID=$(cat "$PID_FILE")
  if kill -0 "$OLD_PID" 2>/dev/null; then
    echo "[start] 停止旧进程 PID=$OLD_PID"
    kill "$OLD_PID"
    sleep 1
  fi
  rm -f "$PID_FILE"
fi

# ── 编译 ────────────────────────────────────────────────
echo "[start] 编译中..."
go build -o bin/crypto-analysis-agent ./cmd/main.go
echo "[start] 编译成功"

# ── 启动 ────────────────────────────────────────────────
nohup ./bin/crypto-analysis-agent > "$LOG_FILE" 2>&1 &
echo $! > "$PID_FILE"
echo "[start] 已启动 PID=$(cat $PID_FILE)，日志: $LOG_FILE"

# ── 等待就绪 ────────────────────────────────────────────
echo "[start] 等待服务就绪..."
for i in $(seq 1 15); do
  sleep 1
  STATUS=$(curl -s --max-time 1 http://localhost:$PORT/api/v1/health 2>/dev/null)
  if [ -n "$STATUS" ]; then
    echo "[start] 服务已就绪 ✅"
    echo "$STATUS" | python3 -m json.tool 2>/dev/null || echo "$STATUS"
    echo ""
    echo "  健康检查:  GET  http://localhost:$PORT/api/v1/health"
    echo "  普通分析:  POST http://localhost:$PORT/api/v1/analyze"
    echo "  流式分析:  POST http://localhost:$PORT/api/v1/analyze/stream"
    echo "  指标监控:  GET  http://localhost:$PORT/metrics"
    echo ""
    exit 0
  fi
  echo "[start] 等待中... ($i/15)"
done

echo "[start] 服务启动超时，查看日志："
tail -20 "$LOG_FILE"
exit 1

