#!/usr/bin/env bash
# Daily PostgreSQL logical backup for Budget Management (retains 30 days).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DC="${SCRIPT_DIR}/dc.sh"
BACKUP_DIR="${BUDGET_BACKUPS_DIR:-/mnt/main/budget-backups}"
mkdir -p "${BACKUP_DIR}"
TS="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="${BACKUP_DIR}/budget-${TS}.sql.gz"

"${DC}" exec -T db pg_dump -U postgres budget | gzip > "${OUT}"
chmod 600 "${OUT}"
find "${BACKUP_DIR}" -name "budget-*.sql.gz" -mtime +30 -delete
echo "Backup written: ${OUT}"
