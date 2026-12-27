#!/bin/bash
# The one container a small host runs: gateway, dashboard and models together, within
# 512 MB and one processor. Checks what only shows there: that it starts, survives losing
# its model process and its Redis, stops cleanly, and comes back from a backup.
#   IMAGE=tomato-together MOCK=tomato-mockllm tests/topology.sh
set -euo pipefail
cd "$(dirname "$0")/.."
IMAGE=${IMAGE:-tomato-together} MOCK=${MOCK:-tomato-mockllm} PORT=${PORT:-18070}
N=topology-$$ U=http://localhost:$PORT DB=postgres://tomato:dev@localhost
pepper=0123456789012345678901234567890123456789
trap 'docker rm -f $N-g $N-p $N-q $N-r $N-m >/dev/null 2>&1; docker network rm $N >/dev/null 2>&1; rm -f /tmp/$N.dump*' EXIT
say() { echo "== $*"; }
die() { echo "FAILED: $*"; docker logs --tail 30 $N-g 2>&1 || true; exit 1; }
until_ok() { for _ in $(seq "$1"); do if eval "$2" >/dev/null 2>&1; then return 0; fi; sleep 1; done; return 1; }

docker network create --subnet 10.77.0.0/24 $N >/dev/null
docker run -d --network $N --ip 10.77.0.50 --name $N-p -p 25432:5432 -e POSTGRES_PASSWORD=dev -e POSTGRES_USER=tomato postgres:16-alpine >/dev/null
docker run -d --network $N --name $N-r redis:7.4-alpine >/dev/null
docker run -d --network $N --name $N-m -e TOKEN_DELAY_MS=150 "$MOCK" >/dev/null
until_ok 30 "docker exec $N-p pg_isready -U tomato -h 127.0.0.1" || die "no database"
gateway() { # database host
  docker run -d --network $N --name $N-g -m 512m --memory-swap 512m --cpus 1 -p "$PORT:8080" -e MOCK_LLM_URL=http://$N-m:8090 -e DATABASE_URL="postgres://tomato:dev@$1:5432/tomato" \
    -e REDIS_URL=redis://$N-r:6379/0 -e KEY_PEPPER=$pepper -e EVAL_HOOKS_ENABLED=true -e EVAL_HOOKS_PER_MINUTE=5 -e CONSOLE_PASSWORD=topology-pass "$IMAGE" >/dev/null
  until_ok 90 "curl -sf $U/readyz | grep '\"degraded\":\[\]' | grep '\"pii_model\":true'" || die "not ready"
}
ask() { curl -s "$U/v1/chat/completions" -H "Authorization: Bearer $KEY" -d "$1"; }
usage() { curl -s "$U/v1/usage" -H "Authorization: Bearer $KEY"; }
HI='{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
STRICT='{"model":"auto","messages":[{"role":"user","content":"ECHO I am Rahul Verma"}],"tomato":{"pii":"strict"}}'

say "starts, answers and hides a name"
gateway $N-p
KEY=$(curl -s "$U/api/eval/team" -d '{"cache":false}' | grep -oE 'tmt_live_[A-Za-z0-9_]+')
ask "$HI" | grep -q '"content"' || die "no answer"
ask "$STRICT" | grep -q 'PERSON_1' || die "strict mode does not work"

say "refuses to make teams without end"
for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do last=$(curl -s -o /dev/null -w '%{http_code}' "$U/api/eval/team" -d '{}'); done # more than two minutes' worth
[ "$last" = 429 ] || die "made a twelfth team: $last"

say "loses its model process: strict requests are refused, others are not, and it comes back"
models() { docker exec $N-g sh -c 'for p in /proc/[0-9]*; do if tr "\0" " " < $p/cmdline 2>/dev/null | grep -q "^python .*serve.py"; then basename $p; fi; done'; }
old=$(models); [ -n "$old" ] || die "no model process found"
docker exec $N-g sh -c "kill -9 $old"
ask '{"model":"auto","messages":[{"role":"user","content":"ECHO I am Priya Sharma"}],"tomato":{"pii":"strict"}}' | grep -q 'pii_check_unavailable' || die "a strict request got through unchecked"
ask "$HI" | grep -q '"content"' || die "an ordinary request failed"
until_ok 60 '[ -n "$(models)" ] && ask "$STRICT" | grep PERSON_1' || die "the models did not come back"
[ "$(models)" != "$old" ] || die "the process was never killed"

say "the database vanishes without a word, as when its host is replaced: the gateway notices, and hears of changes again"
docker network disconnect $N $N-p; sleep 12
ask "$HI" | grep -q 'ledger_unavailable' || die "money was spent that nobody wrote down"
docker network connect --ip 10.77.0.60 $N $N-p # somewhere else: nobody answers on the old connections
until_ok 60 "curl -sf $U/readyz | grep '\"degraded\":\[\]'" || die "still cut off a minute later: $(curl -s $U/readyz)"
docker exec $N-p psql -U tomato -qc "UPDATE teams SET policy = 'best'" >/dev/null
until_ok 45 "ask '$HI' >/dev/null; curl -s -D - -o /dev/null $U/v1/chat/completions -H 'Authorization: Bearer $KEY' -d '$HI' | grep -i 'x-tomato-policy: best'" || die "a change did not arrive"

say "Redis is wiped: the team's spending is still known"
had=$(usage | grep -oE '"spent_inr":[0-9.]+'); [ "$had" != '"spent_inr":0' ] || die "nothing was spent yet"
docker exec $N-r redis-cli flushall >/dev/null; ask "$HI" >/dev/null
until_ok 10 "usage | grep '\"reserved_inr\":0,'" || die "a hold was left behind"
now=$(usage | grep -oE '"spent_inr":[0-9.]+')
awk "BEGIN{exit !(${now#*:} > ${had#*:})}" || die "spending was forgotten: $had, then $now"

say "Redis goes away while a reply streams: its cost is recorded once it is back"
before=$(usage | grep -oE '"requests":[0-9]+')
curl -sN "$U/v1/chat/completions" -H "Authorization: Bearer $KEY" -d '{"model":"auto","stream":true,"messages":[{"role":"user","content":"hello"}]}' > /tmp/$N.dump.sse & stream=$!
sleep 0.5; docker pause $N-r >/dev/null; wait $stream; sleep 4; docker unpause $N-r >/dev/null
grep -q DONE /tmp/$N.dump.sse || die "the reply was cut off"
until_ok 40 "usage | grep '\"reserved_inr\":0,'" || die "a hold was left behind"
after=$(usage | grep -oE '"requests":[0-9]+')
[ "${after#*:}" = $(( ${before#*:} + 1 )) ] || die "counted wrongly: $before, then $after"

say "stops cleanly, finishing the reply it was sending"
curl -sN "$U/v1/chat/completions" -H "Authorization: Bearer $KEY" -d '{"model":"auto","stream":true,"messages":[{"role":"user","content":"hello"}]}' > /tmp/$N.dump.sse & stream=$!
sleep 0.5; docker stop -t 30 $N-g >/dev/null; wait $stream || true
grep -q DONE /tmp/$N.dump.sse || die "the reply was cut off"
[ "$(docker inspect -f '{{.State.ExitCode}} {{.State.OOMKilled}}' $N-g)" = "0 false" ] || die "stopped with $(docker inspect -f '{{.State.ExitCode}} {{.State.OOMKilled}}' $N-g)"
docker rm $N-g >/dev/null

say "comes back from an encrypted backup, in an empty database"
export BACKUP_PASSPHRASE=drill
DATABASE_URL=$DB:25432/tomato scripts/backup.sh /tmp/$N.dump
if DATABASE_URL=$DB:25432/tomato scripts/restore.sh /tmp/$N.dump.enc 2>/dev/null; then die "restored over a database in use"; fi
docker run -d --network $N --name $N-q -p 25433:5432 -e POSTGRES_PASSWORD=dev -e POSTGRES_USER=tomato postgres:16-alpine >/dev/null
until_ok 30 "docker exec $N-q pg_isready -U tomato -h 127.0.0.1" || die "no second database"
DATABASE_URL=$DB:25433/tomato scripts/restore.sh /tmp/$N.dump.enc
gateway $N-q
ask "$HI" | grep -q '"content"' || die "the old key does not work after a restore"
say "all good; memory in use: $(docker stats --no-stream --format '{{.MemUsage}}' $N-g)"
