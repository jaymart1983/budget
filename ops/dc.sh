#!/usr/bin/env bash
# Wrapper for docker compose using the canonical host-local budget.env file.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="${BUDGET_ENV_FILE:-/mnt/user/appdata/budget/env/budget.env}"

if [[ ! -f "${ENV_FILE}" ]]; then
  echo "ERROR: missing ${ENV_FILE}. Copy ops/env/budget.env.example and chmod 600." >&2
  exit 1
fi

exec docker compose -f "${SCRIPT_DIR}/compose.yml" --env-file "${ENV_FILE}" "$@"
