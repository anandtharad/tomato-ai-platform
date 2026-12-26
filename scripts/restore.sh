#!/bin/sh
# Put a backup into an EMPTY database, then start the platform on it.
#
#   DATABASE_URL=postgres://... scripts/restore.sh file
#
# It refuses a database that already has teams. KEY_PEPPER must be the one the backup was
# made with, or no team's key will work. The database must be at least as new a version of
# Postgres as the one that was saved. Needs Docker.
set -eu
: "${DATABASE_URL:?set DATABASE_URL}"
file=${1:?name the backup file}
. "$(dirname "$0")/pg.sh"
sql() { Q=$1 pg 'psql "$DATABASE_URL" -Atqc "$Q"'; }
load() { pg 'pg_restore --no-owner --exit-on-error --single-transaction -d "$DATABASE_URL"'; }
if [ "$(sql "SELECT to_regclass('public.teams') IS NOT NULL")" = t ]; then
  echo "This database is in use. Restore into an empty one." >&2
  exit 1
fi
case $file in
  *.enc) openssl enc -d -aes-256-cbc -pbkdf2 -iter 600000 -pass env:BACKUP_PASSPHRASE -in "$file" | load ;;
  *) load < "$file" ;;
esac
echo "restored: $(sql 'SELECT count(*) FROM teams') teams, $(sql 'SELECT count(*) FROM prompt_versions') prompt versions, $(sql 'SELECT count(*) FROM traces') records"
