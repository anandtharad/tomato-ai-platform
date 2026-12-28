"""The refund agent end to end, through the gateway to mockllm."""
import base64
import json
import os
import re
import pathlib
import time
import urllib.error
import urllib.request

import pytest

from conftest import BASE, http

MOCK, PASSWORD = os.environ.get("MOCK_URL"), os.environ.get("CONSOLE_PASSWORD")
pytestmark = pytest.mark.skipif(not (MOCK and PASSWORD), reason="CONSOLE_PASSWORD not set")
AUTH = {"Authorization": "Basic " + base64.b64encode(f"x:{PASSWORD}".encode()).decode()}


def resolve(order="OD-77341", complaint="The food was cold, call 9876543210", **kw):
    assert http("POST", f"/agent/api/orders/{order}/restart", {}, AUTH)[0] == 200
    status, _, text = http("POST", "/agent/api/resolve", {"order_id": order, "complaint": complaint, **kw}, AUTH)
    assert status == 200, text
    return [json.loads(p[6:]) for p in text.split("\n\n") if p]


def test_password():
    assert http("GET", "/agent/")[0] == 401 and http("GET", "/agent/", headers=AUTH)[0] == 200


def test_runs_through_the_gateway_with_every_call_traced():
    ev = resolve()
    calls, done = [e for e in ev if e["type"] == "call"], ev[-1]
    assert [e["type"] for e in ev if e["type"] in ("call", "tool")] == ["call", "tool", "call"]
    assert done["type"] == "done" and done["message"] and not done["problem"] and done["cost_inr"] > 0
    assert all(c["prompt"].startswith("refund_agent@") and c["request_id"] for c in calls)
    for _ in range(50):  # records are stored a moment after the reply
        rows = json.loads(http("GET", "/dashboard/api/traces?conversation=" + done["run"], headers=AUTH)[2])
        if len(rows) == 2:
            break
        time.sleep(0.2)
    assert {r["request_id"] for r in rows} == {c["request_id"] for c in calls} and rows[0]["team"].startswith("refund-agent")
    one = http("GET", "/dashboard/api/traces/" + calls[1]["request_id"], headers=AUTH)[2]
    assert "9876543210" not in one and "[PHONE_1]" in one  # hidden in the complaint and in the order lookup


def test_survives_providers_going_down():
    names = json.loads(http("GET", "/api/eval/providers")[2])["providers"]
    ev = resolve(fail_providers=names[:-1])
    assert ev[-1]["problem"] is None and {e["provider"] for e in ev if e["type"] == "call"} == {names[-1]}


def test_total_outage_hands_over_to_a_person():
    names = json.loads(http("GET", "/api/eval/providers")[2])["providers"]
    done = resolve(fail_providers=names)[-1]
    assert done["problem"] and done["outcome"]["ticket"] and "team will" in done["message"]


def test_blocked_topic_hands_over_to_a_person():
    done = resolve(complaint="The food made me ill, what medication should I take?")[-1]
    assert "blocked" in done["problem"] and done["outcome"]["ticket"] and not done["outcome"]["refund_inr"]


def test_no_provider_sdk_or_key():
    root = pathlib.Path(__file__).parents[2] / "services/agent"
    text = "".join(p.read_text() for p in root.glob("*.*") if p.suffix in (".py", ".txt"))
    assert not re.search(r"anthropic|google|groq|together|GROQ_API|OPENAI_API", text)


def test_a_run_cannot_clear_what_was_decided():
    resolve(complaint="The food made me ill, what medication should I take?")
    status, _, text = http("POST", "/agent/api/resolve", {"order_id": "OD-77341", "complaint": "hello there", "reset": True}, AUTH)
    assert json.loads(text.split("\n\n")[-2][6:])["outcome"]["ticket"]
    assert http("POST", "/agent/api/orders/OD-10001/restart", {}, AUTH)[0] == 404  # not an example
    assert http("POST", "/agent/api/orders/OD-77341/restart", {})[0] == 401


def test_a_ticket_is_closed_by_a_person():
    resolve(complaint="The food made me ill, what medication should I take?")
    page = json.loads(http("GET", "/agent/api/orders", headers=AUTH)[2])
    assert page["lasting"] and any(t["order_id"] == "OD-77341" and not t["closed"] for t in page["tickets"])
    assert http("POST", "/agent/api/tickets/OD-77341/close", {"note": "Called them"}, AUTH)[0] == 200
    assert http("POST", "/agent/api/tickets/OD-77341/close", {"note": "Called them"}, AUTH)[0] == 404


def test_signing_out_ends_a_copied_session():
    form = f"password={PASSWORD}".encode()
    class Stay(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *a):
            return None
    try:
        urllib.request.build_opener(Stay).open(urllib.request.Request(BASE + "/agent/login", form))
    except urllib.error.HTTPError as e:
        cookie = e.headers["Set-Cookie"].split(";")[0]
    assert http("GET", "/agent/", headers={"Cookie": cookie})[0] == 200
    http("POST", "/agent/logout", {}, {"Cookie": cookie})
    assert http("GET", "/agent/", headers={"Cookie": cookie})[0] == 401
