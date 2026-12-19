#!/usr/bin/env bash
# Zero-surprise deploy script for Unraid: encrypted backup -> migrate -> up -> health check.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ "${1:-}" != "" ]]; then
  export BUDGET_APP_IMAGE="$1"
fi

echo "[deploy] Running pre-deploy encrypted backup (if db is up)..."
if "${SCRIPT_DIR}/dc.sh" ps --status running db | grep -q db; then
  "${SCRIPT_DIR}/backup.sh" || echo "[deploy] Backup skipped (no passphrase yet?)" >&2
fi

echo "[deploy] Running database migrations..."
"${SCRIPT_DIR}/dc.sh" run --rm migrate

echo "[deploy] Starting app and worker..."
"${SCRIPT_DIR}/dc.sh" up -d app worker

echo "[deploy] Waiting for app health..."
for _ in $(seq 1 30); do
  if "${SCRIPT_DIR}/dc.sh" exec -T app python -c "import urllib.request as u; u.urlopen('http://127.0.0.1:8000/healthz', timeout=3)" >/dev/null 2>&1; then
    echo "[deploy] App is healthy!"
    exit 0
  fi
  sleep 2
done

echo "[deploy] ERROR: App did not become healthy within 60s." >&2
exit 1
