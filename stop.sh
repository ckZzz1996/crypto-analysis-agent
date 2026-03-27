#!/usr/bin/env zsh
PID_FILE="/tmp/crypto-agent.pid"

if [ -f "$PID_FILE" ]; then
  PID=$(cat "$PID_FILE")
  if kill -0 "$PID" 2>/dev/null; then
    kill "$PID"
    rm -f "$PID_FILE"
    echo "[stop] 服务已停止 PID=$PID"
  else
    rm -f "$PID_FILE"
    echo "[stop] 进程不存在，已清理 pid 文件"
  fi
else
  pkill -f "bin/crypto-analysis-agent" 2>/dev/null && echo "[stop] 服务已停止" || echo "[stop] 服务未在运行"
fi

