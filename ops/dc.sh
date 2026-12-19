#!/usr/bin/env bash
# Wrapper around docker compose for Unraid production deployment.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_DIR="${BUDGET_ENV_DIR:-/mnt/user/appdata/budget/env}"
HOST_ENV="${ENV_DIR}/host.env"

if [[ -f "$HOST_ENV" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "$HOST_ENV"
  set +a
fi

exec docker compose -f "${SCRIPT_DIR}/compose.yml" "$@"
