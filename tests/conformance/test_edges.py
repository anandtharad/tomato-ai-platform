"""What happens at the edges: refused requests, big holds, and text in odd places."""
import json
import time

import openai
import pytest

from conftest import client, http, new_team, only, providers
from test_guardrails import RAW, SCHEMA, clean, mode, sent, user  # noqa: F401
from test_registry import api, pytestmark  # noqa: F401
from test_strict import STRICT, pytestmark as strict

FIELDS = " ".join(RAW)
TOOL = {"type": "function", "function": {"name": "call_back", "description": "Rings " + FIELDS, "parameters": {
    "type": "object", "properties": {"to": {"type": "string", "description": "such as 9876543210", "enum": ["9876543210", "arjun.k@example.com"]}}}}}


def trace(request_id):
    for _ in range(40):
        t = api("GET", "traces/" + request_id, ok=False)
        if "team" in t:
            return t
        time.sleep(0.2)
    raise AssertionError("not recorded")


@pytest.mark.parametrize("name", providers())
def test_tools_and_schemas_are_cleaned(name):
    ai = client(new_team(rpm=5000))
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=user("hi"), tools=[TOOL], tool_choice="none", extra_headers=only(name))
    seen = json.dumps(sent()["last"][name], ensure_ascii=False)
    assert "call_back" in seen and "[PHONE_1]" in seen and not [x for x in RAW if x in seen], seen
    t = trace(r.headers["x-request-id"])
    assert "call_back" in t["settings"] and not [x for x in RAW if x in t["settings"]]


def test_a_reply_sent_back_for_correction_is_cleaned():
    ai = client(new_team(rpm=5000))
    mode("groq", "badjson_pii")
    r = ai.chat.completions.create(model="auto", messages=user("Decide."), response_format=SCHEMA, extra_headers=only("groq"))
    seen = json.dumps(sent()["last"]["groq"])
    assert r.x_tomato["guardrails"]["schema_repaired"] and "did not satisfy" in seen
    assert "9876543210" not in seen and "[PHONE_1]" in seen


@strict
def test_strict_hides_names_the_model_brings_up():
    ai = client(new_team(rpm=5000, cache=True))
    for p in providers():
        mode(p, "names")
    ids = []
    for _ in range(2):
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=user("Who do I ask for?"), extra_body=STRICT)
        assert r.headers["x-tomato-cache"] == "miss"  # an answer with a name in it is not kept
        ids.append(r.headers["x-request-id"])
        time.sleep(0.7)
    out = trace(ids[0])["output"]
    assert "Rahul" not in out and "[PERSON_1]" in out


@strict
def test_strict_reads_names_in_every_field():
    ai = client(new_team(rpm=5000))
    tool = {"type": "function", "function": {"name": "f", "description": "Ask Rahul Verma, Flat 402, Sai Krupa Apartments, Andheri East", "parameters": {"type": "object", "properties": {}}}}
    ai.chat.completions.create(model="auto", messages=user("hi"), tools=[tool], tool_choice="none", extra_body=STRICT, extra_headers=only("groq"))
    seen = json.dumps(sent()["last"]["groq"])
    assert "Rahul" not in seen and "[PERSON_1]" in seen


@pytest.mark.parametrize("body,code", [(b"{oops", "invalid_json"), ({"model": "auto", "messages": []}, "invalid_value"),
                                       ({"model": "auto", "messages": [{"role": "user", "content": "hi"}], "tomato": {"policy": "luck"}}, "invalid_policy"),
                                       ({"model": "auto", "messages": [], "tomato": {"prompt": {"slug": "nobody_wrote_this"}}}, "invalid_prompt")])
def test_refused_requests_are_on_record(body, code):
    status, headers, text = http("POST", "/v1/chat/completions", body, {"Authorization": "Bearer " + new_team()})
    assert status == 400 and json.loads(text)["error"]["code"] == code
    t = trace({k.lower(): v for k, v in headers.items()}["x-request-id"])
    assert (t["status"], t["error_type"], t["attempts"]) == (400, code, [])


def usage(key):
    return json.loads(http("GET", "/v1/usage", headers={"Authorization": f"Bearer {key}"})[2])


def test_the_hold_covers_all_the_output_allowed():
    key = new_team(budget_inr=1)
    ai = client(key)
    s = ai.chat.completions.create(model="gpt-6-luna", messages=user("Take your time"), stream=True, max_tokens=100_000)
    held = usage(key)["reserved_inr"]
    assert held > 100_000 * 0.50 / 1e6 * 90, held
    with pytest.raises(openai.RateLimitError) as e:  # together they could pass ₹1
        ai.chat.completions.create(model="gpt-6-luna", messages=user("Another"), max_tokens=100_000)
    assert e.value.code == "budget_exceeded"
    list(s)
    for _ in range(40):
        u = usage(key)
        if not u["reserved_inr"]:
            break
        time.sleep(0.1)
    assert u["reserved_inr"] == 0 and 0 < u["spent_inr"] < 0.01 and u["requests"] == 1


def test_a_dearer_stand_in_must_fit_too():
    key = new_team(budget_inr=1)
    ai = client(key)
    slow = ai.chat.completions.create(model="gpt-6-luna", messages=user("Take your time"), stream=True, max_tokens=5_000)
    # The cheap first choice fits in what is left. The one that must step in does not.
    names = [p for p in providers() if p != "anthropic"]
    with pytest.raises(openai.RateLimitError) as e:
        ai.chat.completions.create(model="claude-sonnet-5-6", messages=user("hi"), max_tokens=5_000, extra_headers={"X-Tomato-Chaos": "fail-provider=" + ",".join(names)})
    assert e.value.code == "budget_exceeded"
    list(slow)


def test_over_the_rate_is_refused_quickly_and_ends_on_time():
    key = new_team(rpm=2)
    codes = [http("POST", "/v1/chat/completions", {"model": "auto", "messages": user("hi")}, {"Authorization": "Bearer " + key}) for _ in range(6)]
    assert [c[0] for c in codes].count(200) == 2
    late = {k.lower(): v for k, v in codes[-1][1].items()}
    assert codes[-1][0] == 429 and 50 <= int(late["retry-after"]) <= 60 and late["x-ratelimit-remaining-requests"] == "0"


def test_readiness_says_what_is_missing():
    r = json.loads(http("GET", "/readyz")[2])
    assert r["redis"] == "ok" and r["degraded"] == []


def test_alerts_are_for_the_platform():
    assert isinstance(api("GET", "overview?hours=1")["alerts"], list)
