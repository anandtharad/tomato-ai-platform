"""The MCP server, through the official client."""
import asyncio
import json
import time
import urllib.error
import urllib.request

import httpx2
import pytest
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client

from conftest import BASE, client, http, new_team
from test_registry import AUTH, PASSWORD, api, pytestmark  # noqa: F401


def key(name="tests", **kw):
    return api("POST", "keys", {"name": name, **kw})


KEY = key()["key"] if PASSWORD else ""


def session(work, password=KEY):
    async def go():
        async with httpx2.AsyncClient(headers={"Authorization": f"Bearer {password}"}) as h, streamable_http_client(BASE + "/dashboard/mcp", http_client=h) as s, ClientSession(s[0], s[1]) as c:
            await c.initialize()
            return await work(c)
    return asyncio.run(go())


def ask(tool, **args):
    async def go(c):
        r = await c.call_tool(tool, args)
        return r.is_error, r.content[0].text
    bad, text = session(go)
    return text if bad else json.loads(text)


def raw(body, password=KEY, **headers):
    status, _, text = http("POST", "/dashboard/mcp", body, {"Authorization": f"Bearer {password}", **headers})
    return status, json.loads(text) if text.startswith("{") else text


@pytest.fixture(scope="module")
def team():
    name = f"mcp-{time.time_ns()}"
    made = json.loads(http("POST", "/api/eval/team", {"name": name, "cache": False})[2])
    ai = client(made["api_key"])
    ids = [ai.chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": "Ring 9876543210"}]).headers["x-request-id"] for _ in range(3)]
    for _ in range(40):
        if len(ask("find_requests", find=made["team"])) == 3:
            return made["team"], ids
        time.sleep(0.25)
    raise AssertionError("traces not stored")


def test_every_tool_is_described_and_only_reads():
    tools = session(lambda c: c.list_tools()).tools
    assert len(tools) == 8 and all(t.description and t.annotations.read_only_hint for t in tools)


def test_who_spent_the_most(team):
    r = ask("spend_report", day="today")
    mine = next(t for t in r["highest_first"] if t["team"] == team[0]) if r["count"] <= 25 else None
    assert r["requests"] >= 3 and r["total_inr"] > 0 and not r["complete"] and (mine is None or mine["requests"] == 3)
    spends = [t["spend"] for t in r["highest_first"]]
    assert spends == sorted(spends, reverse=True)
    assert all(" / " in m["model"] for m in ask("spend_report", group_by="model")["highest_first"])
    assert ask("spend_report", day="yesterday")["complete"]


def test_a_request_shows_no_personal_data(team):
    t = ask("get_request", request_id=team[1][0])
    assert t["team"] == team[0] and "[PHONE_1]" in t["input"] and "9876543210" not in json.dumps(t)


def test_the_rest_answer(team):
    b = ask("budget_status", team=team[0])["teams"][0]
    assert b["team"] == team[0] and b["spent_inr"] > 0 and b["at_this_pace_inr"] >= b["spent_inr"] and b["used_percent"] > 0
    assert ask("platform_health")["totals"][0]["requests"] >= 3
    assert any(p["slug"] == "refund_agent" for p in ask("list_prompts")) and ask("get_prompt", name="refund_agent")["versions"]
    assert isinstance(ask("get_experiment"), list)


def test_mistakes_are_explained():
    assert "14 days" in ask("spend_report", day="2020-01-01") and "such as" in ask("spend_report", day="soon")
    assert "on record" in ask("get_request", request_id="req_NOPE")
    call = lambda **p: raw({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": p})[1]["error"]["message"]
    assert "no tool" in call(name="drop_tables") and "no argument" in call(name="spend_report", arguments={"x": "1"}) and "must be text" in call(name="spend_report", arguments={"day": 1})


def test_locked():
    hello = {"jsonrpc": "2.0", "id": 1, "method": "ping"}
    assert raw(hello, password="wrong")[0] == 401 and raw(hello)[0] == 200
    assert raw(hello, **{"Sec-Fetch-Site": "cross-site"})[0] == 403
    assert raw(b"nonsense")[0] == 400 and http("GET", "/dashboard/mcp", headers={"Authorization": f"Bearer {PASSWORD}"})[0] in (404, 405)


def test_a_browser_is_led_to_the_page():
    class Stay(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *a):
            return None
    with pytest.raises(urllib.error.HTTPError) as e:
        urllib.request.build_opener(Stay).open(urllib.request.Request(BASE + "/dashboard/mcp", headers={"Accept": "text/html"}))
    assert e.value.code == 303 and e.value.headers["Location"] == "/dashboard/#mcp"


LIST = {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}


def test_the_platform_password_does_not_open_mcp():
    assert raw(LIST, password=PASSWORD)[0] == 401
    assert http("POST", "/dashboard/mcp", LIST, AUTH)[0] == 401


def test_an_assistant_key_opens_nothing_else():
    for path in ("overview", "teams", "keys", "people", "me", "prompts"):
        assert http("GET", "/dashboard/api/" + path, headers={"Authorization": "Bearer " + KEY})[0] == 401
    assert http("POST", "/v1/chat/completions", {"model": "auto", "messages": [{"role": "user", "content": "hi"}]}, {"Authorization": "Bearer " + KEY})[0] == 401


def test_a_key_for_totals_never_shows_a_prompt():
    k = key(scope="numbers")["key"]
    names = {t["name"] for t in raw(LIST, password=k)[1]["result"]["tools"]}
    assert names == {"spend_report", "budget_status", "platform_health", "get_experiment"}
    r = raw({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "find_requests", "arguments": {}}}, password=k)[1]
    assert "no tool called" in r["error"]["message"]


def test_keys_are_replaced_cancelled_and_never_shown_again():
    k = key("Asha's laptop", days=1)
    new = api("POST", f"keys/{k['id']}/rotate", {})["key"]
    assert raw(LIST, password=k["key"])[0] == 401 and raw(LIST, password=new)[0] == 200
    listed = next(x for x in api("GET", "keys") if x["id"] == k["id"])
    assert listed["last_used"] and new.split("_")[-1] not in json.dumps(api("GET", "keys"))
    api("POST", f"keys/{k['id']}/cancel", {})
    assert raw(LIST, password=new)[0] == 401
    assert next(x for x in api("GET", "keys") if x["id"] == k["id"])["revoked_by"] == "Platform admin"
    assert "ended" in api("POST", f"keys/{k['id']}/rotate", {}, ok=False)["error"]
    assert "365" in api("POST", "keys", {"name": "x", "days": 4000}, ok=False)["error"]
