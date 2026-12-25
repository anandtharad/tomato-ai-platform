"""Strict PII mode, which needs the guard service (make mock-strict)."""
import json
import os

import pytest

from conftest import client, http, new_team, only

MOCK = os.environ.get("MOCK_URL")
pytestmark = pytest.mark.skipif(not (MOCK and os.environ.get("STRICT")), reason="STRICT not set")
STRICT = {"tomato": {"pii": "strict"}}


def ask(ai, text, **kw):
    r = ai.chat.completions.create(model="auto", messages=[{"role": "user", "content": "ECHO " + text}], **kw)
    return r.choices[0].message.content


@pytest.fixture(scope="module")
def ai():
    return client(new_team(rpm=5000))


@pytest.mark.parametrize("text,hidden,kept", [
    ("I am Rahul Verma, Flat 402, Sai Krupa Apartments, Andheri East, order OD-77341", ["Rahul", "Verma", "Sai Krupa"], ["OD-77341", "[PERSON_1]", "[ADDRESS_1]"]),
    ("mera naam Priya Sharma hai, order nahi aaya, 98765 43210 pe call karo", ["Priya", "Sharma", "43210"], ["order nahi aaya", "[PHONE_1]"]),
    ("मेरा नाम सुनीता देवी है और मैं गली नंबर 5, लक्ष्मी नगर, दिल्ली में रहती हूँ", ["सुनीता", "लक्ष्मी नगर"], ["मेरा नाम [PERSON_1] है", "[ADDRESS_1]"]),
    ("Refund to HDFC account 50100234567890, my otp is 482913", ["50100234567890", "482913"], ["[ACCOUNT_1]", "[SECRET_1]"]),
    ("The paneer tikka was cold and I paid Rs 640", [], ["The paneer tikka was cold and I paid Rs 640"]),
])
def test_strict_hides_what_patterns_miss(ai, text, hidden, kept):
    out = ask(ai, text, extra_body=STRICT, extra_headers=only("groq"))
    seen = json.dumps(json.loads(http("GET", "/_state", base=MOCK)[2])["last"]["groq"], ensure_ascii=False)
    assert not [h for h in hidden if h in seen], seen
    assert all(k in out for k in kept), out
    assert ask(ai, text, extra_body={"tomato": {"pii": "strict", "restore_pii": True}}) == text


def test_names_are_untouched_by_default(ai):
    assert ask(ai, "Tell me about Rahul Verma") == "Tell me about Rahul Verma"


def test_team_wide_setting():
    assert "[PERSON_1]" in ask(client(new_team(pii="strict")), "I am Rahul Verma from the support desk")


def test_tool_arguments(ai):
    msgs = [{"role": "user", "content": "hi"}, {"role": "assistant", "content": None, "tool_calls": [
        {"id": "a", "type": "function", "function": {"name": "f", "arguments": '{"note": "Customer Rahul Verma is angry", "order_id": "OD-77341"}'}}]},
        {"role": "tool", "tool_call_id": "a", "content": "ok"}]
    ai.chat.completions.create(model="auto", messages=msgs, extra_body=STRICT, extra_headers=only("groq"))
    seen = json.dumps(json.loads(http("GET", "/_state", base=MOCK)[2])["last"]["groq"])
    assert "Rahul" not in seen and "OD-77341" in seen
