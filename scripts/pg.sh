# Runs Postgres's tools at the version of the database itself: newer ones write backups
# that an older database cannot read. Sourced by backup.sh and restore.sh.
export DATABASE_URL
major=$(docker run --rm --network host -e DATABASE_URL postgres:16-alpine sh -c 'psql "$DATABASE_URL" -Atqc "SELECT current_setting(\$\$server_version_num\$\$)::int / 10000"')
pg() { docker run --rm -i --network host -e DATABASE_URL -e "Q=${Q:-}" "postgres:$major-alpine" sh -c "$1"; }
