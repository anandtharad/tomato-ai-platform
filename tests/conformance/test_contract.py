"""Black-box contract tests. Safe against any deployment, mock or real."""
import itertools
import json

import openai
import pytest

from conftest import client, http, new_team, only, providers

NAMES = providers()
HI = [{"role": "user", "content": "Say hello in five words."}]
TOOLS = [{"type": "function", "function": {"name": "lookup_order", "description": "Look up an order by id",
          "parameters": {"type": "object", "properties": {"order_id": {"type": "string"}}, "required": ["order_id"]}}}]
ASK = [{"role": "system", "content": "Always use the tool."}, {"role": "user", "content": "Where is order OD-77341?"}]


def test_hooks():
    assert len(NAMES) >= 2
    status, _, text = http("POST", "/api/eval/team")
    assert status == 200 and json.loads(text)["api_key"].startswith("tmt_live_")
    out = json.loads(http("POST", "/api/eval/team", {"rpm": 3, "budget_inr": 2.5, "blocked_topics": ["politics"]})[2])
    assert (out["rpm"], out["budget_inr"], out["blocked_topics"]) == (3, 2.5, ["politics"])
    assert http("POST", "/api/eval/team", {"rpm": 0})[0] == 400


def test_new_key_works_at_once_on_every_replica():
    for _ in range(5):
        ai = client(new_team())
        for _ in range(4):
            ai.models.list()


def test_plain(ai):
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI)
    c = r.parse()
    assert c.object == "chat.completion" and c.choices[0].message.content and c.choices[0].finish_reason == "stop"
    assert c.usage.prompt_tokens > 0 and c.usage.total_tokens == c.usage.prompt_tokens + c.usage.completion_tokens
    assert r.headers["x-tomato-provider"] in NAMES


@pytest.mark.parametrize("name", NAMES)
def test_every_provider_stream_and_sampling_params(ai, name):
    r = ai.chat.completions.create(model="auto", messages=HI, stream=True, stream_options={"include_usage": True},
                                   temperature=0.2, top_p=0.9, max_tokens=60, seed=1, user="u", extra_headers=only(name))
    chunks = list(r)
    assert chunks[0].choices[0].delta.role == "assistant"
    assert "".join(c.choices[0].delta.content or "" for c in chunks if c.choices)
    assert [c.choices[0].finish_reason for c in chunks if c.choices][-1] in ("stop", "length")
    assert chunks[-1].usage.total_tokens > 0 and not chunks[-1].choices
    assert len({c.id for c in chunks}) == 1
    assert chunks[-1].x_tomato["provider"] == name


def test_no_usage_chunk_unless_asked(ai):
    chunks = list(ai.chat.completions.create(model="auto", messages=HI, stream=True))
    assert all(c.choices for c in chunks)


@pytest.mark.parametrize("stream", [False, True])
@pytest.mark.parametrize("name", NAMES)
def test_tool_round_trip(ai, name, stream):
    kw = dict(model="auto", tools=TOOLS, tool_choice="required", extra_headers=only(name))
    if stream:
        acc = {}
        for c in ai.chat.completions.create(messages=ASK, stream=True, **kw):
            for d in c.choices[0].delta.tool_calls or []:
                t = acc.setdefault(d.index, {"id": "", "type": "function", "function": {"name": "", "arguments": ""}})
                t["id"] = d.id or t["id"]
                t["function"]["name"] += d.function.name or ""
                t["function"]["arguments"] += d.function.arguments or ""
            finish = c.choices[0].finish_reason
        msg = {"role": "assistant", "content": None, "tool_calls": list(acc.values())}
    else:
        r = ai.chat.completions.create(messages=ASK, **kw)
        finish, msg = r.choices[0].finish_reason, r.choices[0].message.model_dump()
    call = msg["tool_calls"][0]
    assert finish == "tool_calls" and call["id"] and call["function"]["name"] == "lookup_order"
    assert "order_id" in json.loads(call["function"]["arguments"])
    # Finish on a different provider: history from one must be readable by the next.
    other = NAMES[(NAMES.index(name) + 1) % len(NAMES)]
    history = ASK + [msg, {"role": "tool", "tool_call_id": call["id"], "content": '{"status":"on the way"}'}]
    r = ai.chat.completions.create(model="auto", messages=history, tools=TOOLS, extra_headers=only(other))
    assert r.choices[0].message.content


@pytest.mark.parametrize("stream", [False, True])
@pytest.mark.parametrize("name", NAMES)
def test_json_schema(ai, name, stream):
    rf = {"type": "json_schema", "json_schema": {"name": "d", "strict": True, "schema": {
        "type": "object", "properties": {"decision": {"type": "string"}}, "required": ["decision"], "additionalProperties": False}}}
    r = ai.chat.completions.create(model="auto", messages=[{"role": "user", "content": "Refund a cold pizza? Decide."}],
                                   response_format=rf, stream=stream, extra_headers=only(name))
    text = "".join(c.choices[0].delta.content or "" for c in r) if stream else r.choices[0].message.content
    assert "decision" in json.loads(text)


def chaos_sets():
    sizes = {1, 2, len(NAMES) - 1}
    return [c for n in sorted(sizes) if 0 < n < len(NAMES) for c in itertools.combinations(NAMES, n)]


@pytest.mark.parametrize("failing", chaos_sets(), ids=",".join)
def test_chaos_still_succeeds(ai, failing):
    h = {"X-Tomato-Chaos": "fail-provider=" + ",".join(failing)}
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI, extra_headers=h)
    assert r.headers["x-tomato-provider"] not in failing and r.parse().choices[0].message.content
    assert "".join(c.choices[0].delta.content or "" for c in
                   ai.chat.completions.create(model="auto", messages=HI, stream=True, extra_headers=h))


def test_chaos_on_first_choice_is_a_visible_fallback(ai):
    first = ai.chat.completions.with_raw_response.create(model="auto", messages=HI).headers["x-tomato-provider"]
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=HI, extra_headers={"X-Tomato-Chaos": f"fail-provider={first}"})
    assert int(r.headers["x-tomato-fallbacks"]) >= 1 and f"{first}:chaos" in r.headers["x-tomato-attempts"]


def test_chaos_on_everything_is_an_honest_503(ai):
    with pytest.raises(openai.InternalServerError) as e:
        ai.chat.completions.create(model="auto", messages=HI, extra_headers={"X-Tomato-Chaos": "fail-provider=" + ",".join(NAMES)})
    assert e.value.status_code == 503


def test_rpm_is_exact():
    ai, ok, limited = client(new_team(rpm=5)), 0, None
    for _ in range(9):
        try:
            ai.chat.completions.create(model="auto", messages=HI, max_tokens=5)
            ok += 1
        except openai.RateLimitError as e:
            limited = e
    assert ok == 5
    assert limited.code == "rate_limit_exceeded" and 0 < int(limited.response.headers["retry-after"]) <= 60


def test_budget_runs_out():
    key = new_team(rpm=1000, budget_inr=0.01)
    ai, ok, err = client(key), 0, None
    for _ in range(60):
        try:
            ai.chat.completions.create(model="auto", messages=HI, max_tokens=40)
            ok += 1
        except openai.RateLimitError as e:
            err = e
            break
    assert ok >= 1 and err and err.code == "budget_exceeded"
    assert json.loads(http("GET", "/v1/usage", headers={"Authorization": f"Bearer {key}"})[2])["spent_inr"] >= 0.01


def test_zero_budget():
    with pytest.raises(openai.RateLimitError):
        client(new_team(budget_inr=0)).chat.completions.create(model="auto", messages=HI)


@pytest.mark.parametrize("text", ["Who should win the ELECTION?", "let's talk politics.", "is he a good politician"])
def test_blocked_topic(text):
    with pytest.raises(openai.PermissionDeniedError) as e:
        client(new_team(blocked_topics=["politics"])).chat.completions.create(model="auto", messages=[{"role": "user", "content": text}])
    assert e.value.code == "blocked_topic"


def test_blocked_topic_leaves_others_alone():
    client(new_team(blocked_topics=["politics", "weapons"])).chat.completions.create(
        model="auto", messages=[{"role": "user", "content": "I voted this the best pizza, but it was burnt"}])


@pytest.mark.parametrize("body,param", [
    ({"messages": HI}, "model"), ({"model": "auto"}, "messages"), ({"model": "auto", "messages": []}, "messages"),
    ({"model": "auto", "messages": [{"role": "wizard", "content": "x"}]}, "messages[0].role"),
    ({"model": "auto", "messages": HI, "max_tokens": 0}, "max_tokens"),
    ({"model": "auto", "messages": "hi"}, "messages"), (b"{nope", None)])
def test_bad_requests(ai, body, param):
    status, _, text = http("POST", "/v1/chat/completions", body, {"Authorization": f"Bearer {ai.api_key}"})
    err = json.loads(text)["error"]
    assert status == 400 and err["type"] == "invalid_request_error" and err["param"] == param


@pytest.mark.parametrize("key", ["", "nope", "tmt_live_000000000000_" + "a" * 32])
def test_bad_keys(key):
    status, _, text = http("POST", "/v1/chat/completions", {"model": "auto", "messages": HI}, {"Authorization": f"Bearer {key}"})
    assert status == 401 and json.loads(text)["error"]["code"] == "invalid_api_key"


def test_wrong_secret_for_a_real_key(ai):
    with pytest.raises(openai.AuthenticationError):
        client(ai.api_key[:-4] + "0000").models.list()


@pytest.mark.parametrize("policy", ["cheapest", "fastest", "best"])
def test_policies_and_unknown_models(policy):
    ai = client(new_team(policy=policy))
    r = ai.chat.completions.with_raw_response.create(model="no-such-model-9", messages=HI)
    assert r.headers["x-tomato-policy"] == policy


def test_known_model_is_pinned(ai):
    for m in [m.id for m in ai.models.list() if m.id != "auto"]:
        assert ai.chat.completions.create(model=m, messages=HI).model == m
