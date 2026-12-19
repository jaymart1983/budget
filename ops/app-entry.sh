#!/usr/bin/env bash
# Dual-process entrypoint for app container: Uvicorn on 127.0.0.1:8000 + isolated cloudflared tunnel.
# Set BUDGET_TUNNEL=off for local testing without Cloudflare Tunnel.
set -euo pipefail

log() { printf '[app-entry] %s\n' "$*" >&2; }

tunnel_token="${TUNNEL_TOKEN:-}"
unset TUNNEL_TOKEN TUNNEL_TOKEN_FILE
tunnel_mode="${BUDGET_TUNNEL:-on}"
unset BUDGET_TUNNEL

if [[ "$tunnel_mode" != "off" && -z "$tunnel_token" ]]; then
  log "TUNNEL_TOKEN is empty. Set TUNNEL_TOKEN in app.env or BUDGET_TUNNEL=off for local dev."
  exit 64
fi

pids=()
stop_all() {
  local pid
  for pid in "${pids[@]}"; do
    kill -TERM "$pid" 2>/dev/null || true
  done
}
on_signal() {
  log "Stopping all processes."
  stop_all
  wait || true
  exit 0
}
trap on_signal TERM INT

bind_host="${BUDGET_BIND_HOST:-127.0.0.1}"
if [[ "$tunnel_mode" == "off" ]]; then
  bind_host="${BUDGET_BIND_HOST:-0.0.0.0}"
fi

log "Starting Uvicorn on ${bind_host}:8000"
uvicorn budget.main:app \
  --host "$bind_host" --port 8000 \
  --proxy-headers --forwarded-allow-ips 127.0.0.1 \
  --no-server-header --timeout-graceful-shutdown 20 &
pids+=("$!")

if [[ "$tunnel_mode" != "off" ]]; then
  log "Starting cloudflared with --no-autoupdate"
  env -i PATH=/usr/local/bin:/usr/bin:/bin HOME=/tmp TUNNEL_TOKEN="$tunnel_token" \
    cloudflared tunnel --no-autoupdate --metrics 127.0.0.1:20241 run &
  pids+=("$!")
else
  log "BUDGET_TUNNEL=off; skipping cloudflared."
fi
unset tunnel_token

rc=0
wait -n "${pids[@]}" || rc=$?
log "A process exited with status $rc; stopping sibling processes."
stop_all
wait || true
if [[ $rc -eq 0 ]]; then
  rc=70
fi
exit "$rc"
