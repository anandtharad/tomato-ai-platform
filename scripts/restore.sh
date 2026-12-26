#!/bin/sh
# Put a backup into an EMPTY database, then start the platform on it.
#
#   DATABASE_URL=postgres://... scripts/restore.sh file
#
# It refuses a database that already has teams. KEY_PEPPER must be the one the backup was
# made with, or no team's key will work.
set -eu
: "${DATABASE_URL:?set DATABASE_URL}"
file=${1:?name the backup file}
if command -v pg_restore >/dev/null && [ "$(pg_restore --version | grep -oE '[0-9]+' | head -1)" -ge 16 ]; then
  sql() { psql "$DATABASE_URL" -Atqc "$1"; }
  load() { pg_restore --no-owner --exit-on-error --single-transaction -d "$DATABASE_URL"; }
else
  sql() { docker run --rm --network host -e DATABASE_URL -e Q="$1" postgres:16-alpine sh -c 'psql "$DATABASE_URL" -Atqc "$Q"'; }
  load() { docker run --rm -i --network host -e DATABASE_URL postgres:16-alpine sh -c 'pg_restore --no-owner --exit-on-error --single-transaction -d "$DATABASE_URL"'; }
fi
if [ "$(sql "SELECT to_regclass('public.teams') IS NOT NULL")" = t ]; then
  echo "This database is in use. Restore into an empty one." >&2
  exit 1
fi
case $file in
  *.enc) openssl enc -d -aes-256-cbc -pbkdf2 -iter 600000 -pass env:BACKUP_PASSPHRASE -in "$file" | load ;;
  *) load < "$file" ;;
esac
echo "restored: $(sql 'SELECT count(*) FROM teams') teams, $(sql 'SELECT count(*) FROM prompt_versions') prompt versions, $(sql 'SELECT count(*) FROM traces') records"
