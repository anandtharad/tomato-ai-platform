#!/bin/sh
# Save the platform's database: teams, keys (hashed), prompts, evals, people, records and
# the refund agent's history. Budgets are in Redis; see docs/RUNBOOK.md.
#
#   DATABASE_URL=postgres://... scripts/backup.sh [file]
#
# Set BACKUP_PASSPHRASE to encrypt the file. Without it, keep the file somewhere private:
# it holds prompts and replies, though with personal data already replaced.
# Needs Docker, or pg_dump of version 16 or later.
set -eu
: "${DATABASE_URL:?set DATABASE_URL}"
file=${1:-tomato-$(date -u +%Y%m%d-%H%M).dump}
umask 077
if command -v pg_dump >/dev/null && [ "$(pg_dump --version | grep -oE '[0-9]+' | head -1)" -ge 16 ]; then
  dump() { pg_dump -Fc --no-owner "$DATABASE_URL"; }
else
  dump() { docker run --rm --network host -e DATABASE_URL postgres:16-alpine sh -c 'pg_dump -Fc --no-owner "$DATABASE_URL"'; }
fi
if [ -n "${BACKUP_PASSPHRASE:-}" ]; then
  file=$file.enc
  dump > "$file.part.plain"
  openssl enc -aes-256-cbc -pbkdf2 -iter 600000 -salt -pass env:BACKUP_PASSPHRASE -in "$file.part.plain" -out "$file.part"
  rm -f "$file.part.plain"
else
  dump > "$file.part"
fi
[ -s "$file.part" ] || { echo "nothing was saved" >&2; exit 1; }
mv "$file.part" "$file"
echo "saved $file ($(wc -c < "$file") bytes)"
