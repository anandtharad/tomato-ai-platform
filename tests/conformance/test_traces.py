"""Trace pipeline and dashboard API. Needs CONSOLE_PASSWORD and mockllm."""
import base64
import json
import os
import time
import uuid

import openai
import pytest

from conftest import client, http, new_team

MOCK, PASSWORD = os.environ.get("MOCK_URL"), os.environ.get("CONSOLE_PASSWORD")
pytestmark = pytest.mark.skipif(not (MOCK and PASSWORD), reason="CONSOLE_PASSWORD not set")
HI = [{"role": "user", "content": "hello"}]


def api(path, password=PASSWORD):
    auth = base64.b64encode(f"grader:{password}".encode()).decode()
    status, _, text = http("GET", "/dashboard/" + path, headers={"Authorization": "Basic " + auth})
    return status, json.loads(text) if status in (200, 404, 503) and path.startswith("api/") else text


def wait_for(path, ready, seconds=10):
    end = time.time() + seconds
    while True:
        body = api(path)[1]
        if ready(body):
            return body
        assert time.time() < end, body
        time.sleep(0.2)


def test_password_is_required():
    assert http("GET", "/dashboard/api/traces")[0] == 401 and api("api/overview", "wrong")[0] == 401 and api("api/overview", "")[0] == 401
    assert api("")[0] == 200


def test_one_trace_has_everything():
    conv = "conv-" + uuid.uuid4().hex[:8]
    ai = client(new_team(name="trace-test"))
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": "ECHO call 9876543210"}],
        extra_headers={"X-Tomato-Chaos": "fail-provider=anthropic"}, extra_body={"tomato": {"conversation_id": conv}})
    ai.chat.completions.create(model="auto", messages=HI, extra_body={"tomato": {"conversation_id": conv}})
    assert len(wait_for("api/traces?conversation=" + conv, lambda b: len(b) == 2)) == 2
    t = api("api/traces/" + r.headers["x-request-id"])[1]
    body = r.parse()
    assert t["team"].startswith("trace-test-") and t["requested_model"] == "auto" and t["model"] == body.model
    assert (t["prompt_tokens"], t["completion_tokens"]) == (body.usage.prompt_tokens, body.usage.completion_tokens)
    assert t["cost"] == pytest.approx(body.x_tomato["cost_inr"]) and t["cost"] > 0
    assert t["fallbacks"] == 1 and [a["outcome"] for a in t["attempts"]] == ["chaos", "ok"]
    assert t["pii"] == {"PHONE": 1} and "[PHONE_1]" in t["input"] and "9876543210" not in json.dumps(t)
    assert t["latency_ms"] > 0 and t["overhead_us"] > 0 and t["config_version"] > 0
    assert api("api/traces/nope")[0] == 404


def test_every_request_is_recorded_whatever_happened():
    key = new_team(name="count-test", rpm=40, blocked_topics=["politics"])
    ai = client(key)
    for i in range(45):
        try:
            text = "vote" if i % 10 == 0 else "nul \x00 byte" if i % 10 == 1 else "hello"
            r = ai.chat.completions.create(model="auto", messages=[{"role": "user", "content": text}], stream=i % 2 == 0)
            if i % 2 == 0:
                list(r)
        except (openai.RateLimitError, openai.PermissionDeniedError):
            pass
    team = json.loads(http("GET", "/v1/usage", headers={"Authorization": f"Bearer {key}"})[2])["team"]
    rows = wait_for("api/traces?q=" + team, lambda b: len(b) == 45)
    got = {s: sum(r["status"] == s for r in rows) for s in (200, 403, 429)}
    assert got == {200: 40, 403: 5, 429: 0}, got


def test_overview_adds_up():
    ai = client(new_team(name="sum-test", policy="best"))  # dear models: the page lists the 40 teams that spent most
    total = sum(ai.chat.completions.create(model="auto", messages=HI).x_tomato["cost_inr"] for _ in range(7))
    row = wait_for("api/overview?hours=1", lambda b: any(t["team"].startswith("sum-test") and t["requests"] % 7 == 0 for t in b["teams"]))
    t = next(t for t in row["teams"] if t["team"].startswith("sum-test"))
    assert t["spend"] == pytest.approx(total) and t["month_spend"] == pytest.approx(total)
    assert row["totals"][0]["requests"] == sum(s["requests"] for s in row["series"])
    assert row["health"] and row["queue"]["waiting"] is not None


def test_each_decision_can_be_followed():
    ai = client(new_team(cache=True, rpm=1000))

    def ask(text):
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": text}])
        time.sleep(0.4)
        rid = r.headers["x-request-id"]
        return r.headers, wait_for("api/traces/" + rid, lambda t: t.get("request_id") == rid)

    h, t = ask("Is oat milk healthy?")
    first = t["why"]["models"][0]
    assert first["model"] == h["x-tomato-model"] and first["price_micro"] > 0 and first["state"] in ("closed", "half_open")
    assert [m["price_micro"] for m in t["why"]["models"]][0] == min(m["price_micro"] for m in t["why"]["models"])  # the policy is "cheapest"
    assert [(e["state"], e["kind"]) for e in t["ledger"]] == [("settled", "call")] and t["ledger"][0]["charged"] == pytest.approx(t["cost"])
    if json.loads(http("GET", "/readyz")[2]).get("cache") == "semantic":
        _, t = ask("Is almond milk healthy?")
        assert (t["why"]["closest"], t["why"]["refused"]) == ("Is oat milk healthy?", "one word replaced")
    _, t = ask("Where is my order?")
    assert t["why"]["cache_skip"] == "personal" and t["cache"] == ""
