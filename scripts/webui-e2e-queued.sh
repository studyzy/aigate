#!/usr/bin/env bash
# 在共享开发机上串行排队运行 WebUI Playwright e2e：不杀任何占用端口的进程。
# 用法：bash scripts/webui-e2e-queued.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
PORT_LIST="18080 19090 19091"
DEADLINE=$(( $(date +%s) + 900 ))

port_busy() {
  local p=$1
  if command -v ss >/dev/null 2>&1; then
    if ss -ltn 2>/dev/null | awk '{print $4}' | grep -qE "[:.]${p}$"; then
      return 0
    fi
  elif command -v lsof >/dev/null 2>&1; then
    if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
      return 0
    fi
  else
    if (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
      exec 3<&- 3>&-
      return 0
    fi
  fi
  # 兜底：无 ss/lsof 时也能发现已有 HTTP 服务（与 run.sh 的探测语义一致）
  if [[ "$p" == "18080" ]]; then
    curl -sf --max-time 2 "http://127.0.0.1:18080/healthz" >/dev/null 2>&1 && return 0
  else
    curl -sf --max-time 2 "http://127.0.0.1:${p}/" >/dev/null 2>&1 && return 0
  fi
  return 1
}

ports_busy() {
  local p
  for p in $PORT_LIST; do
    if port_busy "$p"; then
      return 0
    fi
  done
  return 1
}

attempt=0
while true; do
  while ports_busy; do
    if [[ $(date +%s) -ge $DEADLINE ]]; then
      echo "WebUI e2e ports 18080/19090/19091 still busy after 15 minutes; refusing to kill other sessions' processes." >&2
      exit 75
    fi
    echo "Waiting for WebUI e2e ports 18080/19090/19091 to become free ..."
    sleep 30
  done

  set +e
  bash "$ROOT/webui/e2e/run.sh" 2>&1 | tee /tmp/webui-e2e-queued.log
  rc=${PIPESTATUS[0]}
  set -e
  if [[ $rc -eq 0 ]]; then
    exit 0
  fi
  # run.sh 遇占用直接 exit 1，错误文案是 "port <addr> already in use"；
  # 即使该占用已在那几秒内释放，也要按端口竞争重试，而不是让整个门禁失败。
  if ports_busy || grep -qiE 'port .*already in use' /tmp/webui-e2e-queued.log; then
    attempt=$((attempt + 1))
    if [[ $attempt -gt 3 ]]; then
      echo "WebUI e2e failed to acquire fixed ports after 3 retries (last rc=$rc)." >&2
      exit "$rc"
    fi
    echo "Lost port race; retry $attempt/3 after 30s ..."
    sleep 30
    continue
  fi
  exit "$rc"
done
