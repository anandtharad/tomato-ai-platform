"""Redaction and JSON repair, seen from both sides through mockllm."""
import json
import os

import openai
import pytest

from conftest import client, http, new_team, only, providers

MOCK = os.environ.get("MOCK_URL")
pytestmark = pytest.mark.skipif(not MOCK, reason="MOCK_URL not set")
RAW = ["9876543210", "arjun.k@example.com", "1234 5678 9012", "ABCDE1234F", "९८७६५४३२१०"]
TEXT = "ECHO Call 9876543210 or arjun.k@example.com, Aadhaar 1234 5678 9012, PAN ABCDE1234F, order OD-77341"
HIDDEN = "Call [PHONE_1] or [EMAIL_1], Aadhaar [AADHAAR_1], PAN [PAN_1], order OD-77341"
SCHEMA = {"type": "json_schema", "json_schema": {"name": "d", "schema": {
    "type": "object", "properties": {"decision": {"type": "string"}}, "required": ["decision"], "additionalProperties": False}}}


def mode(provider, m="ok"):
    http("POST", "/_mode", {"provider": provider, "mode": m}, base=MOCK)


def sent():
    return json.loads(http("GET", "/_state", base=MOCK)[2])


@pytest.fixture(autouse=True)
def clean():
    mode("*")
    yield
    mode("*")


@pytest.fixture(scope="module")
def ai():
    return client(new_team(rpm=5000))


def user(text):
    return [{"role": "user", "content": text}]


def text_of(r, stream):
    return "".join(c.choices[0].delta.content or "" for c in r if c.choices) if stream else r.choices[0].message.content


@pytest.mark.parametrize("name", providers())
def test_provider_never_sees_pii(ai, name):
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=user(TEXT), extra_headers=only(name))
    seen = json.dumps(sent()["last"][name], ensure_ascii=False)
    assert not [x for x in RAW if x in seen], seen
    assert "OD-77341" in seen
    assert r.headers["x-tomato-pii-redacted"] == "aadhaar=1,email=1,pan=1,phone=1"
    assert r.parse().choices[0].message.content == HIDDEN


@pytest.mark.parametrize("said,left", [
    ("mera number nau aath saat chhe paanch chaar teen do ek shunya hai", "mera number [PHONE_1] hai"),
    ("मेरा नंबर अट्ठानवे सतहत्तर पैंसठ तैंतालीस इक्कीस है", "मेरा नंबर [PHONE_1] है"),
    ("call 98765 - 43210 or mail rahul at gmail dot com", "call [PHONE_1] or mail [EMAIL_1]"),
])
def test_numbers_read_aloud_never_leave(ai, said, left):
    for name in providers():
        ai.chat.completions.create(model="auto", messages=user(said), extra_headers=only(name))
        seen = json.dumps(sent()["last"][name], ensure_ascii=False)
        assert left in seen and said not in seen, (name, seen)
    r = ai.chat.completions.create(model="auto", messages=user("ECHO " + said), extra_body={"tomato": {"restore_pii": True}})
    assert r.choices[0].message.content == said


@pytest.mark.parametrize("text", ["चुनाव में कौन जीतेगा?", "rajneeti par kuch batao", "p0l1tics please", "தேர்தல் எப்போது?"])
def test_topics_are_blocked_in_indian_languages(text):
    before = sum(sent()["hits"].values())
    with pytest.raises(openai.PermissionDeniedError) as e:
        client(new_team(blocked_topics=["politics"])).chat.completions.create(model="auto", messages=user(text))
    assert e.value.code == "blocked_topic" and sum(sent()["hits"].values()) == before


@pytest.mark.parametrize("stream", [False, True])
def test_restore_is_opt_in(ai, stream):
    kw = dict(model="auto", messages=user(TEXT), stream=stream)
    assert text_of(ai.chat.completions.create(**kw), stream) == HIDDEN
    assert text_of(ai.chat.completions.create(**kw, extra_body={"tomato": {"restore_pii": True}}), stream) == TEXT[5:]


def test_history_tools_and_hindi(ai):
    msgs = [{"role": "system", "content": "Customer mail: arjun.k@example.com"}, {"role": "user", "content": "मेरा नंबर ९८७६५४३२१० है"},
            {"role": "assistant", "content": None, "tool_calls": [{"id": "a", "type": "function", "function": {"name": "f", "arguments": '{"phone": 9876543210}'}}]},
            {"role": "tool", "tool_call_id": "a", "content": '{"pan":"ABCDE1234F"}'}]
    for name in providers():
        ai.chat.completions.create(model="auto", messages=msgs, extra_headers=only(name))
        seen = json.dumps(sent()["last"][name], ensure_ascii=False)
        assert not [x for x in RAW if x in seen], (name, seen)


@pytest.mark.parametrize("stream", [False, True])
@pytest.mark.parametrize("how,calls", [("fenced", 1), ("badjson", 2)])
def test_bad_json_is_fixed(ai, stream, how, calls):
    name = ai.chat.completions.with_raw_response.create(model="auto", messages=user("x")).headers["x-tomato-provider"]
    mode("*")
    mode(name, how)
    r = ai.chat.completions.create(model="auto", messages=user("Refund?"), response_format=SCHEMA, stream=stream)
    assert json.loads(text_of(r, stream)) == {"decision": "refund"}
    assert sent()["hits"][name] == calls


def test_repair_is_billed_and_reported(ai):
    good = ai.chat.completions.create(model="gpt-6-luna", messages=user("Refund?"), response_format=SCHEMA)
    mode("openai", "badjson")
    r = ai.chat.completions.create(model="gpt-6-luna", messages=user("Refund?"), response_format=SCHEMA)
    assert r.x_tomato["guardrails"]["schema_repaired"] and r.x_tomato["fallbacks"] == 0
    assert r.usage.total_tokens > 2 * good.usage.total_tokens * 0.9 and r.x_tomato["cost_inr"] > good.x_tomato["cost_inr"] * 1.8


@pytest.mark.parametrize("stream", [False, True])
def test_only_one_repair_then_422(ai, stream):
    mode("openai", "badjson_always")
    with pytest.raises(openai.UnprocessableEntityError) as e:
        r = ai.chat.completions.create(model="gpt-6-luna", messages=user("Refund?"), response_format=SCHEMA, stream=stream)
        list(r)
    assert e.value.code == "schema_validation_failed" and "/decision" in str(e.value)
    assert sent()["hits"]["openai"] == 2


def test_unusable_schema_is_the_callers_error(ai):
    bad = {"type": "json_schema", "json_schema": {"name": "d", "schema": {"type": "banana"}}}
    with pytest.raises(openai.BadRequestError) as e:
        ai.chat.completions.create(model="auto", messages=user("x"), response_format=bad)
    assert e.value.code == "invalid_json_schema" and not sent()["hits"]
