"""Shadow traffic and A/B routing."""
import json
import time
import uuid

import openai
import pytest

from conftest import client, http, new_team, only, providers
from test_registry import MOCK, api, pytestmark  # noqa: F401

TRIAL = "gemini-3.5-flash-lite"  # never the cheapest, so never chosen by itself


@pytest.fixture
def team():
    name = f"x-{time.time_ns()}"
    made = json.loads(http("POST", "/api/eval/team", {"name": name, "rpm": 5000, "cache": False})[2])
    return made["team"], client(made["api_key"]), made["api_key"]


@pytest.fixture
def start(team):
    names = []

    def go(kind, percent, **kw):
        names.append("e" + uuid.uuid4().hex[:8])
        api("POST", "experiments", {"name": names[-1], "kind": kind, "team": team[0], "model": TRIAL, "percent": percent, **kw})
        time.sleep(0.5)
        return names[-1]
    yield go
    for n in names:
        api("POST", f"experiments/{n}/stop", {})


def ask(ai, who=None, headers=None, **kw):
    r = ai.chat.completions.with_raw_response.create(model=kw.pop("model", "auto"), messages=[{"role": "user", "content": "hello"}], extra_headers=headers or {},
                                                     extra_body={"tomato": {"conversation_id": who}} if who else {}, **kw)
    return r.headers


def report(name, ready):
    for _ in range(40):
        e = api("GET", "experiments/" + name)
        if ready(e):
            return e
        time.sleep(0.25)
    raise AssertionError(e)


def test_ab_splits_callers_and_sticks(team, start):
    name = start("ab", 40)
    arms = {}
    for i in range(100):
        h = ask(team[1], f"c{i}")
        exp, arm = h["x-tomato-experiment"].split(":")
        assert exp == name and (h["x-tomato-model"] == TRIAL) is (arm == "b")
        arms[f"c{i}"] = arm
    assert 22 <= list(arms.values()).count("b") <= 58
    assert all(ask(team[1], c)["x-tomato-experiment"].endswith(":" + arms[c]) for c in list(arms)[:15])
    e = report(name, lambda e: len(e["arms"]) == 2 and sum(a["requests"] for a in e["arms"]) == 115)
    assert all(a["cost_per_1000"] > 0 and a["p50"] is not None for a in e["arms"]) and e["quality"] == {"needed": 20}


def test_ab_never_costs_an_answer(team, start):
    start("ab", 100)
    h = ask(team[1], headers={"X-Tomato-Chaos": "fail-provider=google"})
    assert h["x-tomato-experiment"].endswith(":b") and h["x-tomato-provider"] != "google"


def test_callers_who_name_a_model_are_left_out(team, start):
    start("ab", 100)
    assert "x-tomato-experiment" not in ask(team[1], model="openai/gpt-oss-20b")
    other = client(new_team())
    assert "x-tomato-experiment" not in ask(other)


def test_scores_decide_quality(team, start):
    name = start("ab", 50)
    n = {"a": 0, "b": 0}
    for i in range(400):
        if min(n.values()) >= 45:
            break
        h = ask(team[1], f"s{i}")
        arm = h["x-tomato-experiment"][-1]
        good = n[arm] % 10 < (9 if arm == "b" else 3)
        n[arm] += 1
        assert http("POST", "/v1/feedback", {"request_id": h["x-request-id"], "score": float(good)}, {"Authorization": "Bearer " + team[2]})[0] == 200
    e = report(name, lambda e: len(e["arms"]) == 2 and sum(a["scores"] for a in e["arms"]) == sum(n.values()))
    q = e["quality"]
    assert q["verdict"] == "better" and 0 < q["low"] < q["diff"] < q["high"] and q["diff"] > 0.4


def test_few_or_equal_scores_decide_nothing(team, start):
    name = start("ab", 50, matters=10)
    n, talker = {"a": 0, "b": 0}, None
    while min(n.values()) < 25:
        h = ask(team[1], f"s{sum(n.values())}")
        arm = h["x-tomato-experiment"][-1]
        n[arm] += 1
        assert http("POST", "/v1/feedback", {"request_id": h["x-request-id"], "score": float(n[arm] % 5 > 0)}, {"Authorization": "Bearer " + team[2]})[0] == 200
        talker = f"s{sum(n.values()) - 1}" if arm == "b" else talker
    for _ in range(30):  # one caller who complains again and again is still one caller
        h = ask(team[1], talker)
        assert http("POST", "/v1/feedback", {"request_id": h["x-request-id"], "score": 0.0}, {"Authorization": "Bearer " + team[2]})[0] == 200
    q = report(name, lambda e: len(e["arms"]) == 2 and sum(a["scores"] for a in e["arms"]) == sum(n.values()) + 30)["quality"]
    assert q["verdict"] == "open" and q["low"] < 0 < q["high"] and q["missing"] > 100


def test_feedback_is_checked(team):
    auth = {"Authorization": "Bearer " + team[2]}
    rid = ask(team[1])["x-request-id"]
    assert http("POST", "/v1/feedback", {"request_id": rid, "score": 1})[0] == 401
    for bad in ({"request_id": rid}, {"request_id": rid, "score": 2}, {"request_id": "nope", "score": 1}, {}):
        assert http("POST", "/v1/feedback", bad, auth)[0] == 400


def test_shadow_is_invisible_and_compared(team, start):
    name = start("shadow", 100)
    for stream in (False, True):
        for _ in range(3):
            if stream:
                r = team[1].chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": "Call 9876543210"}], stream=True)
                assert "".join(c.choices[0].delta.content or "" for c in r.parse() if c.choices)
                h = r.headers
            else:
                h = ask(team[1])
            assert h["x-tomato-model"] != TRIAL and "x-tomato-experiment" not in h
    e = report(name, lambda e: len(e["arms"]) == 2 and e["arms"][1]["requests"] == 6 and len(e["pairs"]) == 6)
    assert e["comparable"] == 6 and e["arms"][0]["requests"] == 6 and e["arms"][1]["failed"] == 0
    assert "9876543210" not in json.dumps(e) and "[PHONE_1]" in json.dumps(e)
    spent = json.loads(http("GET", "/v1/usage", headers={"Authorization": "Bearer " + team[2]})[2])
    assert spent["requests"] == 6  # the team does not pay for copies


def test_a_failing_shadow_hurts_nobody(team, start):
    name = start("shadow", 100)
    http("POST", "/_mode", {"provider": "google", "mode": "500"}, base=MOCK)
    try:
        for _ in range(3):
            assert ask(team[1])["x-tomato-fallbacks"] == "0"
        e = report(name, lambda e: e["arms"][1]["requests"] == 3)
        assert e["arms"][1]["failed"] == 3
    finally:
        http("POST", "/_mode", {"provider": "*"}, base=MOCK)


@pytest.mark.parametrize("bad,msg", [({"kind": "x"}, "shadow or ab"), ({"percent": 0}, "between 1%"), ({"model": "nope"}, "serves that model"), ({"team": "nobody"}, "no team")])
def test_mistakes_are_explained(team, bad, msg):
    assert msg in api("POST", "experiments", {"name": "e-bad", "kind": "ab", "team": team[0], "model": TRIAL, "percent": 5, **bad}, ok=False)["error"]


def test_one_of_a_kind_at_a_time(team, start):
    start("ab", 10)
    assert "already running" in api("POST", "experiments", {"name": "e2" + uuid.uuid4().hex[:6], "kind": "ab", "team": team[0], "model": TRIAL, "percent": 5}, ok=False)["error"]
