"""Does every rupee survive? Real gateways are killed, cut off and robbed of their Redis,
and then the ledger, Redis and the simulated providers' own count have to agree.

Needs an empty Postgres database and a Redis that may be wiped, and the built programs:
  cd services/gateway && go build -o /tmp/bin/ ./cmd/gateway ./cmd/mockllm
  BIN=/tmp/bin DATABASE_URL=postgresql://… REDIS_URL=redis://… python -m pytest tests/crash
"""
import concurrent.futures
import json
import os
import signal
import socket
import subprocess
import threading
import time
import urllib.error
import urllib.request
from urllib.parse import urlsplit

import psycopg
import pytest
import redis

BIN, DB, RD = os.environ.get("BIN"), os.environ.get("DATABASE_URL"), os.environ.get("REDIS_URL")
pytestmark = pytest.mark.skipif(not (BIN and DB and RD), reason="BIN, DATABASE_URL and REDIS_URL are not set")
MOCK = "http://127.0.0.1:8090"


def http(method, url, body=None, key=None, headers=None):
    h = {"Content-Type": "application/json", **({"Authorization": "Bearer " + key} if key else {}), **(headers or {})}
    req = urllib.request.Request(url, json.dumps(body).encode() if body is not None else None, h, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return r.status, {k.lower(): v for k, v in r.headers.items()}, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, {k.lower(): v for k, v in e.headers.items()}, e.read().decode()


def until(what, seconds=15):
    end = time.time() + seconds
    while time.time() < end:
        try:
            if got := what():
                return got
        except (OSError, psycopg.Error, redis.RedisError):
            pass
        time.sleep(0.05)
    raise AssertionError("it did not happen in time")


class Line:
    """A connection to Postgres that can be cut."""

    def __init__(self, target):
        self.target, self.cut, self.open = target, False, []
        self.server = socket.create_server(("127.0.0.1", 0))
        self.port = self.server.getsockname()[1]
        threading.Thread(target=self.accept, daemon=True).start()

    def accept(self):
        while True:
            down, _ = self.server.accept()
            if self.cut:
                down.close()
                continue
            up = socket.create_connection(self.target)
            self.open += [down, up]
            for a, b in ((down, up), (up, down)):
                threading.Thread(target=self.copy, args=(a, b), daemon=True).start()

    def copy(self, a, b):
        try:
            while data := a.recv(65536):
                b.sendall(data)
        except OSError:
            pass
        for s in (a, b):
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

    def down(self):
        self.cut = True
        for s in self.open:
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
        self.open = []

    def up(self):
        self.cut = False


class Gateway:
    def __init__(self, port, line, **env):
        u = urlsplit(DB)
        db = DB.replace(f"{u.hostname}:{u.port}", f"127.0.0.1:{line.port}")
        self.url = f"http://127.0.0.1:{port}"
        self.log = open(f"/tmp/crash-{port}.log", "a")
        self.p = subprocess.Popen([BIN + "/gateway"], stdout=self.log, stderr=self.log, env={
            "PATH": os.environ["PATH"], "DATABASE_URL": db, "REDIS_URL": RD, "KEY_PEPPER": "0123456789" * 4, "MOCK_LLM_URL": MOCK, "EVAL_HOOKS_ENABLED": "true",
            "EVAL_HOOKS_PER_MINUTE": "100000", "PORT": str(port), "METRICS_ADDR": f"127.0.0.1:{port + 1000}", "TTFT_TIMEOUT_MS": "1500", "IDLE_TIMEOUT_MS": "1500", "GLOBAL_DAILY_CAP_INR": "100000", **env})
        until(lambda: http("GET", self.url + "/readyz")[0] == 200)

    def ask(self, key, text="hello", **kw):
        headers = kw.pop("headers", None)
        return http("POST", self.url + "/v1/chat/completions", {"model": "gpt-6-luna", "messages": [{"role": "user", "content": text}], **kw}, key, headers)

    def stream(self, key, text="hello", **kw):
        """Returns the open response, after its first words."""
        body = {"model": "gpt-6-luna", "stream": True, "messages": [{"role": "user", "content": text}], **kw}
        req = urllib.request.Request(self.url + "/v1/chat/completions", json.dumps(body).encode(), {"Content-Type": "application/json", "Authorization": "Bearer " + key})
        r = urllib.request.urlopen(req, timeout=30)
        r.readline()
        return r

    def team(self, **kw):
        kw.setdefault("cache", False)
        return json.loads(http("POST", self.url + "/api/eval/team", {"rpm": 100000, **kw})[2])["api_key"]

    def usage(self, key):
        return json.loads(http("GET", self.url + "/v1/usage", key=key)[2])

    def kill(self, how=signal.SIGKILL):
        self.p.send_signal(how)
        self.p.wait(30)


@pytest.fixture(scope="module")
def world():
    u = urlsplit(DB)
    line = Line((u.hostname, u.port))
    mock = subprocess.Popen([BIN + "/mockllm"], env={"TOKEN_DELAY_MS": "100"}, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    until(lambda: http("GET", MOCK + "/healthz")[0] == 200)
    store = redis.Redis.from_url(RD, decode_responses=True)
    store.flushdb()
    with psycopg.connect(DB, autocommit=True) as db:
        yield line, store, db
    mock.kill()


@pytest.fixture
def one(world):
    line, _, _ = world
    line.up()
    http("POST", MOCK + "/_mode", {"provider": "*"})
    g = Gateway(18181, line)
    yield g
    line.up()
    if g.p.poll() is None:
        g.kill(signal.SIGTERM)


def team_id(db, key):
    return db.execute("SELECT team_id::text FROM api_keys WHERE key_id = %s", (key.split("_")[2],)).fetchone()[0]


def rows(db, key):
    return db.execute("SELECT state, charged_micro, held_micro, provider, kind FROM ledger WHERE team_id = %s ORDER BY opened_at, id", (team_id(db, key),)).fetchall()


def closed(db, key, n=1):
    return until(lambda: (r := rows(db, key)) and len(r) >= n and all(x[0] != "open" for x in r) and r)


def agree(g, db, key):
    """Redis and the ledger say the same, and nothing is running."""
    def same():
        u = g.usage(key)
        paid = sum(r[1] for r in rows(db, key))
        return u["reserved_inr"] == 0 and round(u["spent_inr"] * 1e6) == paid and (paid,)
    return until(same)[0]


def hits():
    return sum(json.loads(http("GET", MOCK + "/_state")[2])["hits"].values())


def test_a_wiped_redis_does_not_give_the_budget_back(one, world):
    _, store, db = world
    key = one.team(budget_inr=0.006)
    until(lambda: one.ask(key, max_tokens=50)[0] == 429, 60)
    spent = agree(one, db, key)
    store.flushdb()
    assert round(one.usage(key)["spent_inr"] * 1e6) == spent
    store.flushdb()
    status, _, text = one.ask(key, max_tokens=50)
    assert status == 429 and json.loads(text)["error"]["code"] == "budget_exceeded"
    assert agree(one, db, key) == spent


def test_redis_is_wiped_while_a_reply_streams(one, world):
    _, store, db = world
    key = one.team(budget_inr=5)
    r = one.stream(key)
    store.flushdb()
    assert one.ask(key)[0] == 200  # finds no balance, and has it rebuilt with the running call in it
    assert "DONE" in r.read().decode()
    assert agree(one, db, key) > 0 and len(rows(db, key)) == 2


def test_a_killed_gateway_leaves_its_call_on_record(one, world):
    line, store, db = world
    key = one.team(budget_inr=5)
    before = hits()
    one.stream(key)
    one.kill()
    assert hits() == before + 1
    (state, charged, held, provider, _), = rows(db, key)
    assert (state, charged, provider) == ("open", 0, "openai") and held > 0
    store.flushdb()  # and Redis with it
    other = Gateway(18182, line)
    try:
        assert other.ask(key)[0] == 200
        assert round(other.usage(key)["reserved_inr"] * 1e6) >= held  # still held, until it is found and charged
    finally:
        other.kill(signal.SIGTERM)


def test_killed_after_the_reply_before_it_is_recorded(one, world):
    line, _, db = world
    key = one.team(budget_inr=5)
    r = one.stream(key)
    line.down()  # nothing more can be written
    assert "DONE" in r.read().decode()
    time.sleep(0.3)
    one.kill()
    line.up()
    assert [x[0] for x in rows(db, key)] == ["open"]  # known, and still to be charged


def test_without_postgres_nothing_is_spent_unrecorded(one, world):
    line, _, db = world
    key, cached = one.team(budget_inr=5), one.team(budget_inr=5, cache=True)
    assert one.ask(cached, "What is your refund policy?")[0] == 200
    until(lambda: one.ask(cached, "What is your refund policy?")[1].get("x-tomato-cache") == "hit-exact")
    assert one.ask(key)[0] == 200
    new = one.team(budget_inr=5)
    line.down()
    before = hits()
    assert one.ask(new)[0] == 503  # its balance was never read, so nobody can say what is left of it
    for _ in range(5):
        status, h, text = one.ask(key)
        assert status == 503 and json.loads(text)["error"]["code"] == "ledger_unavailable", text
        assert "retry-after" in h
    assert hits() == before
    assert one.ask(cached, "What is your refund policy?")[1]["x-tomato-cache"] == "hit-exact"
    line.up()
    until(lambda: one.ask(key)[0] == 200)
    assert {r[0] for r in closed(db, key)} <= {"released", "settled"} and agree(one, db, key) > 0


def test_a_crowd_on_two_gateways_cannot_pass_a_budget(one, world):
    line, store, db = world
    two = Gateway(18182, line)
    try:
        key = one.team(budget_inr=0.05)
        with concurrent.futures.ThreadPoolExecutor(50) as pool:
            got = list(pool.map(lambda i: (one, two)[i % 2].ask(key, f"q{i}", max_tokens=60), range(150)))
        assert {g[0] for g in got} == {200, 429}
        told = sum(round(json.loads(g[2])["x_tomato"]["cost_inr"] * 1e6) for g in got if g[0] == 200)
        assert agree(one, db, key) == told
        assert told <= 50_000 + max(r[2] for r in rows(db, key))  # one request may use up what is left
        assert len(rows(db, key)) == sum(g[0] == 200 for g in got)
    finally:
        two.kill(signal.SIGTERM)


def test_each_call_of_a_request_has_its_own_row(one, world):
    _, _, db = world
    refused = one.team(budget_inr=5)
    http("POST", MOCK + "/_mode", {"provider": "openai", "mode": "429"})
    assert one.ask(refused)[0] == 200
    first, second = closed(db, refused, 2)
    assert first[:2] == ("released", 0) and first[3] == "openai" and second[0] == "settled" and second[1] > 0

    silent = one.team(budget_inr=5)
    http("POST", MOCK + "/_mode", {"provider": "openai", "mode": "hang"})
    assert one.ask(silent)[0] == 200
    first, second = closed(db, silent, 2)
    assert first[:2] == ("unresolved", 0) and first[2] > 0 and second[0] == "settled"  # nobody knows if it will be billed

    http("POST", MOCK + "/_mode", {"provider": "*"})
    http("POST", MOCK + "/_mode", {"provider": "openai", "mode": "badjson"})
    repaired = one.team(budget_inr=5)
    schema = {"type": "json_schema", "json_schema": {"name": "d", "schema": {"type": "object", "properties": {"decision": {"type": "string"}}, "required": ["decision"], "additionalProperties": False}}}
    assert one.ask(repaired, "Refund?", response_format=schema)[0] == 200
    assert [r[0] for r in closed(db, repaired, 2)] == ["settled", "settled"]
    for key in (refused, silent, repaired):
        agree(one, db, key)


def test_a_caller_who_hangs_up_is_still_charged(one, world):
    _, _, db = world
    key = one.team(budget_inr=5)
    r = one.stream(key)
    r.fp.raw._sock.shutdown(socket.SHUT_RDWR) if hasattr(r.fp, "raw") else r.close()
    (state, charged, *_), = closed(db, key)
    assert state in ("settled", "estimated") and charged > 0
    agree(one, db, key)


def test_a_clean_stop_leaves_nothing_open(one, world):
    _, _, db = world
    key = one.team(budget_inr=5)
    r = one.stream(key)
    stop = threading.Thread(target=one.kill, args=(signal.SIGTERM,))
    stop.start()
    assert "DONE" in r.read().decode()
    stop.join()
    assert [x[0] for x in rows(db, key)] == ["settled"]


def test_going_back_and_forth_loses_nothing(one, world):
    line, _, db = world
    key = one.team(budget_inr=5)
    assert one.ask(key)[0] == 200
    first = agree(one, db, key)
    one.kill(signal.SIGTERM)
    old = Gateway(18182, line, LEDGER="off")
    assert old.ask(key)[0] == 200 and len(rows(db, key)) == 1
    until(lambda: old.usage(key)["reserved_inr"] == 0)
    total = round(old.usage(key)["spent_inr"] * 1e6)
    old.kill(signal.SIGTERM)
    assert total > first
    new = Gateway(18183, line)
    try:
        assert new.ask(key)[0] == 200
        assert agree(new, db, key) > total
        assert [r[1] for r in rows(db, key) if r[4] == "opening"] == [total - first]
    finally:
        new.kill(signal.SIGTERM)


@pytest.mark.parametrize("mode", ["500", "503", "overloaded", "abort"])
def test_a_provider_that_breaks_may_still_send_a_bill(one, world, mode):
    """Only a refusal is written off. After any other failure nobody knows, and the page says so."""
    _, _, db = world
    http("POST", MOCK + "/_mode", {"provider": "openai", "mode": mode})
    key = one.team(budget_inr=5)
    assert one.ask(key)[0] == 200
    first, second = closed(db, key, 2)
    if mode == "abort":  # it had begun to answer, so what it said is counted
        assert first[0] == "estimated" and 0 < first[1] <= first[2]
    else:
        assert first[:2] == ("unresolved", 0) and first[2] > 0
    assert second[0] == "settled"
    agree(one, db, key)
    known = one.usage(key)["spent_known"]
    if mode != "abort":
        assert known["unresolved_calls"] == 1 and known["unresolved_inr"] == 0 and known["unresolved_at_most_inr"] == pytest.approx(first[2] / 1e6)
        assert known["estimated_inr"] == 0 and known["reported_inr"] == pytest.approx(second[1] / 1e6)


@pytest.mark.parametrize("mode", ["usage_text", "usage_negative", "usage_huge", "usage_none"])
@pytest.mark.parametrize("stream", [False, True])
def test_a_count_that_makes_no_sense_is_replaced_by_ours(one, world, mode, stream):
    _, _, db = world
    http("POST", MOCK + "/_mode", {"provider": "openai", "mode": mode})
    key = one.team(budget_inr=5)
    if stream:
        assert "DONE" in one.stream(key).read().decode()
    else:
        status, _, text = one.ask(key)
        assert status == 200 and "on the way" in text
    (state, charged, held, provider, _), = closed(db, key)
    assert (state, provider) == ("estimated", "openai") and 0 < charged <= held
    known = one.usage(key)["spent_known"]
    assert known["reported_inr"] == 0 and known["estimated_inr"] == pytest.approx(agree(one, db, key) / 1e6)
