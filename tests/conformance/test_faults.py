"""Fault injection through mockllm. Needs MOCK_URL; run without xdist, since modes are global."""
import json
import os
import time

import openai
import pytest

from conftest import client, http, new_team, only

MOCK = os.environ.get("MOCK_URL")
pytestmark = pytest.mark.skipif(not MOCK, reason="MOCK_URL not set")
HI = [{"role": "user", "content": "hello"}]


def mode(provider, m="ok"):
    http("POST", "/_mode", {"provider": provider, "mode": m}, base=MOCK)


def hits():
    return json.loads(http("GET", "/_state", base=MOCK)[2])["hits"]


@pytest.fixture(autouse=True)
def clean():
    mode("*")
    yield
    mode("*")


@pytest.fixture(scope="module")
def ai():
    return client(new_team(rpm=5000))


def first(ai):
    return ai.chat.completions.with_raw_response.create(model="auto", messages=HI).headers["x-tomato-provider"]


def recovered(ai, name):
    """Wait for the breakers opened by a test to close again."""
    mode("*")
    end = time.time() + 40
    good = 0
    while time.time() < end and good < 6:
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI)
        good = good + 1 if r.headers["x-tomato-provider"] == name else 0
        time.sleep(0.05 if good else 0.5)
    assert good >= 6, f"{name} never came back"


def test_chaos_costs_no_provider_call_and_never_trips_the_breaker(ai):
    name = first(ai)
    before = hits().get(name, 0)
    for _ in range(60):
        ai.chat.completions.create(model="auto", messages=HI, extra_headers={"X-Tomato-Chaos": f"fail-provider={name}"})
    assert hits().get(name, 0) == before
    assert first(ai) == name


@pytest.mark.parametrize("how", ["429", "500", "401", "bad400"])
@pytest.mark.parametrize("stream", [False, True])
def test_upstream_errors_fall_back(ai, how, stream):
    name = first(ai)
    mode(name, how)
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI, stream=stream)
    assert r.headers["x-tomato-provider"] != name and int(r.headers["x-tomato-fallbacks"]) == 1
    if stream:
        assert list(r.parse())
    recovered(ai, name)


def test_hang_falls_back_within_the_deadline(ai):
    name = first(ai)
    mode(name, "hang")
    t = time.time()
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI)
    assert f"{name}:timeout" in r.headers["x-tomato-attempts"] and 1.4 < time.time() - t < 3
    recovered(ai, name)


@pytest.mark.parametrize("how", ["abort", "silent_mid"])
def test_mid_response_failure(ai, how):
    name = first(ai)
    mode(name, how)
    # Nothing was sent yet, so a non-streaming caller never notices.
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI)
    assert r.headers["x-tomato-provider"] != name and r.parse().choices[0].message.content
    # A streaming caller has half an answer: it must get an error, not silence.
    with pytest.raises(openai.APIError, match="part-way"):
        list(ai.chat.completions.create(model="auto", messages=HI, stream=True))
    recovered(ai, name)


def test_breaker_stops_paying_for_a_dead_provider_then_recovers(ai):
    name = first(ai)
    mode(name, "500")
    for _ in range(40):
        ai.chat.completions.create(model="auto", messages=HI)
    # Two replicas, each opens after five straight failures.
    assert hits()[name] <= 14, hits()
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI)
    assert name in r.headers.get("x-tomato-breaker-skipped", "")
    recovered(ai, name)


def test_everything_down_is_a_clean_error_then_recovers(ai):
    names = json.loads(http("GET", "/api/eval/providers")[2])["providers"]
    name = first(ai)
    for n in names:
        mode(n, "500")
    for _ in range(3):
        t = time.time()
        with pytest.raises(openai.InternalServerError) as e:
            ai.chat.completions.create(model="auto", messages=HI)
        assert e.value.status_code == 502 and time.time() - t < 2, "a certain failure must be quick"
    mode("*")
    # Breaker is advice: with every one of them possibly open, requests still go out.
    assert ai.chat.completions.create(model="auto", messages=HI).choices
    recovered(ai, name)


def test_usage_and_cost_match_the_provider(ai):
    key = new_team()
    r = client(key).chat.completions.create(model="gpt-6-luna", messages=HI)
    fx = float(os.environ.get("INR_PER_USD", "92.95"))
    want = (r.usage.prompt_tokens * 0.10 + r.usage.completion_tokens * 0.50) / 1e6 * fx
    assert r.x_tomato["cost_inr"] == pytest.approx(want, abs=2e-6)
    for _ in range(20):
        u = json.loads(http("GET", "/v1/usage", headers={"Authorization": f"Bearer {key}"})[2])
        if u["reserved_inr"] == 0 and u["requests"]:
            break
        time.sleep(0.05)
    assert u["tokens"] == r.usage.total_tokens and u["spent_inr"] == pytest.approx(want, abs=2e-6)


def test_hangup_is_billed_and_releases_the_hold():
    key = new_team()
    s = client(key).chat.completions.create(model="auto", messages=HI, stream=True)
    next(iter(s))
    s.close()
    for _ in range(40):
        u = json.loads(http("GET", "/v1/usage", headers={"Authorization": f"Bearer {key}"})[2])
        if u["requests"] and not u["reserved_inr"]:
            break
        time.sleep(0.1)
    assert u["requests"] == 1 and u["reserved_inr"] == 0 and u["spent_inr"] > 0
