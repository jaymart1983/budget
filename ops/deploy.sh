#!/usr/bin/env bash
# Deploy or upgrade Budget Management on Unraid (pull or local build, migrate, restart).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DC="${SCRIPT_DIR}/dc.sh"

MODE="${1:-pull}"

echo "==> Ensuring database is running and healthy"
"${DC}" up -d db

echo "==> Applying PostgreSQL migrations (budget_owner)"
"${DC}" --profile tools run --rm migrate

if [[ "${MODE}" == "--build" ]]; then
  echo "==> Building Budget single-binary image locally"
  "${DC}" build app
else
  echo "==> Pulling latest Budget image"
  "${DC}" pull app cloudflared
fi

echo "==> Starting Budget app + cloudflared sidecar"
"${DC}" up -d --remove-orphans app cloudflared

echo "==> Waiting for app container health"
for i in $(seq 1 30); do
  status="$(docker inspect --format '{{.State.Health.Status}}' budget-app-1 2>/dev/null || echo starting)"
  if [[ "${status}" == "healthy" ]]; then
    echo "Budget app is healthy."
    exit 0
  fi
  sleep 2
done
echo "WARNING: budget-app-1 did not report healthy within 60s" >&2
docker logs --tail 40 budget-app-1 || true
exit 1
