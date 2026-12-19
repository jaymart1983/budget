#!/usr/bin/env bash
# Encrypted PostgreSQL backup script for Unraid (writes to /mnt/main/budget-backups).
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BACKUP_DIR="${BUDGET_BACKUPS_DIR:-/mnt/main/budget-backups}"
PASSPHRASE_FILE="${BUDGET_SECRETS_DIR:-/mnt/user/appdata/budget/secrets}/backup_passphrase"

mkdir -p "$BACKUP_DIR"
if [[ ! -s "$PASSPHRASE_FILE" ]]; then
  echo "Missing backup passphrase file: $PASSPHRASE_FILE" >&2
  exit 1
fi

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_FILE="${BACKUP_DIR}/budget-${STAMP}.sql.gz.enc"

"${SCRIPT_DIR}/dc.sh" exec -T db pg_dump -U postgres -d budget --no-owner \
  | gzip -9 \
  | openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt -pass "file:${PASSPHRASE_FILE}" -out "$OUT_FILE"

chmod 600 "$OUT_FILE"
# Keep last 30 backups
ls -1t "${BACKUP_DIR}"/budget-*.sql.gz.enc 2>/dev/null | tail -n +31 | xargs -r rm -f
echo "Backup written: $OUT_FILE"
