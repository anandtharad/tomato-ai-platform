"""Signing in, and what each role may do."""
import json
import time
from concurrent.futures import ThreadPoolExecutor
import urllib.parse
import urllib.request

import pytest

from conftest import BASE, client, http, new_team
from test_registry import PASSWORD, api, pytestmark  # noqa: F401


def login(email, password, **headers):
    status, h, text = http("POST", "/dashboard/api/login", {"email": email, "password": password}, headers)
    cookie = h.get("Set-Cookie") or h.get("set-cookie") or ""
    return status, cookie.split(";")[0], cookie, json.loads(text)


def as_(cookie, method, path, body=None):
    status, _, text = http(method, "/dashboard/" + path, body, {"Cookie": cookie})
    return status, json.loads(text) if text[:1] in "{[" and text else text


def person(role, team=""):
    """Add someone and sign in as them, with a password of their own."""
    mail = f"p{time.time_ns()}@example.com"
    first = api("POST", "people", {"name": "Test " + role, "email": mail, "role": role, "team": team})["password"]
    status, cookie, _, _ = login(mail, first)
    assert status == 200 and as_(cookie, "GET", "api/overview")[0] == 403  # a first password only lets you replace it
    assert as_(cookie, "POST", "api/me/password", {"old": first, "new": "a-good-password-1"})[0] == 200
    return mail, cookie


@pytest.fixture(scope="module")
def two_teams():
    out = []
    for n in ("mine", "theirs"):
        made = json.loads(http("POST", "/api/eval/team", {"name": f"{n}-{time.time_ns()}", "cache": False})[2])
        r = client(made["api_key"]).chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": "hello from " + n}])
        out.append((made["team"], made["team_id"], r.headers["x-request-id"]))
    for _ in range(40):
        if all(len(api("GET", "traces?q=" + t[0])) == 1 for t in out):
            return out
        time.sleep(0.25)
    raise AssertionError("traces not stored")


def test_the_page_is_open_but_the_data_is_not():
    status, _, text = http("GET", "/dashboard/")
    assert status == 200 and "Sign in" in text
    for path in ("overview", "traces", "teams", "prompts", "runs", "experiments", "people", "me"):
        assert http("GET", "/dashboard/api/" + path)[0] == 401
    assert http("GET", "/dashboard/api/overview", headers={"Cookie": "tomato_session=made-up"})[0] == 401


def test_sign_in_and_out():
    status, cookie, full, _ = login("admin", PASSWORD, **{"X-Forwarded-For": f"t{time.time_ns()}"})
    assert status == 200 and "HttpOnly" in full and "SameSite=Strict" in full
    assert as_(cookie, "GET", "api/me")[1]["role"] == "admin" and as_(cookie, "GET", "api/people")[0] == 200
    assert as_(cookie, "POST", "api/me/logout")[0] == 200 and as_(cookie, "GET", "api/me")[0] == 401


def test_wrong_passwords_look_the_same_and_run_out():
    mail, _ = person("viewer")
    a, b = login(mail, "wrong-password"), login("nobody@example.com", "wrong-password")
    assert a[0] == b[0] == 401 and a[3] == b[3] and not a[1]
    seen = [login(mail, "wrong-password")[0] for _ in range(9)]
    assert seen[-1] == 429 and login(mail, "a-good-password-1")[0] == 429


NEW_TEAM = {"name": "x", "rpm": 5, "policy": "cheapest", "budget_inr": 1, "token_budget": None, "hard_stop": True, "strict_pii": False, "blocked_topics": [], "cache": False, "cache_threshold": 0.9, "cache_ttl_seconds": 60}


@pytest.mark.parametrize("role,prompts,runs,people,teams", [("viewer", 403, 200, 403, 403), ("builder", 200, 200, 403, 403), ("admin", 200, 200, 200, 200)])
def test_roles(role, prompts, runs, people, teams):
    _, c = person(role)
    assert as_(c, "GET", "api/overview?hours=1")[0] == as_(c, "GET", "api/traces")[0] == as_(c, "GET", "api/teams")[0] == 200
    slug = f"t_auth_{time.time_ns()}"
    assert as_(c, "POST", f"api/prompts/{slug}/versions", {"messages": [{"role": "user", "content": "x"}], "variables": {}})[0] == prompts
    assert as_(c, "GET", "api/runs")[0] == runs and as_(c, "GET", "api/people")[0] == people
    assert as_(c, "POST", "api/teams", {**NEW_TEAM, "name": f"t-{time.time_ns()}"})[0] == teams
    can = as_(c, "GET", "api/me")[1]["can"]
    assert ("prompts" in can) is (prompts == 200) and ("people" in can) is (people == 200)


def test_a_team_member_sees_only_their_team(two_teams):
    (mine, my_id, my_req), (theirs, their_id, their_req) = two_teams
    _, c = person("team", mine)
    o = as_(c, "GET", "api/overview?hours=1")[1]
    assert o["totals"][0]["requests"] == 1 and [t["team"] for t in o["teams"]] == [mine] and sum(m["requests"] for m in o["models"]) == 1
    rows = as_(c, "GET", "api/traces")[1]
    assert [r["request_id"] for r in rows] == [my_req]
    for q in (f"q={theirs}", f"team={theirs}", f"q={their_req}", f"conversation={their_req}"):
        assert as_(c, "GET", "api/traces?" + q)[1] == []
    assert as_(c, "GET", "api/traces/" + my_req)[0] == 200 and as_(c, "GET", "api/traces/" + their_req)[0] == 404
    assert [t["name"] for t in as_(c, "GET", "api/teams?q=")[1]] == [mine]
    assert as_(c, "GET", "api/teams/" + my_id)[0] == 200 and as_(c, "GET", "api/teams/" + their_id)[0] == 422
    for path in ("runs", "experiments", "people", "datasets"):
        assert as_(c, "GET", "api/" + path)[0] == 403
    assert as_(c, "POST", "mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/list"})[0] == 403
    assert as_(c, "POST", f"api/teams/{my_id}/keys", {"rpm": 1})[0] == 403


def test_taking_access_away_works_at_once():
    mail, c = person("builder")
    me = next(p for p in api("GET", "people") if p["email"] == mail)
    body = {"name": me["name"], "email": mail, "role": "viewer", "team": ""}
    api("PUT", "people/" + me["id"], body)
    assert as_(c, "POST", "api/experiments", {})[0] == 403
    api("PUT", "people/" + me["id"], {**body, "enabled": False})
    assert as_(c, "GET", "api/me")[0] == 401 and login(mail, "a-good-password-1")[0] == 401
    api("PUT", "people/" + me["id"], {**body, "enabled": True})
    first = api("POST", f"people/{me['id']}/reset", {})["password"]
    assert as_(c, "GET", "api/me")[0] == 401 and login(mail, "a-good-password-1")[0] == 401 and login(mail, first)[0] == 200


def test_changing_a_password_signs_out_everywhere_else():
    mail, c = person("viewer")
    other = login(mail, "a-good-password-1")[1]
    assert "at least 10" in as_(c, "POST", "api/me/password", {"old": "a-good-password-1", "new": "short"})[1]["error"]
    assert "not right" in as_(c, "POST", "api/me/password", {"old": "nope", "new": "another-password-2"})[1]["error"]
    assert as_(c, "POST", "api/me/password", {"old": "a-good-password-1", "new": "another-password-2"})[0] == 200
    assert as_(c, "GET", "api/me")[0] == 200 and as_(other, "GET", "api/me")[0] == 401


def test_changes_are_signed():
    mail, c = person("admin")
    made = as_(c, "POST", "api/teams", {**NEW_TEAM, "name": f"t-{time.time_ns()}"})[1]
    assert api("GET", "teams/" + made["id"])["changes"][0]["who"] == "Test admin"
    me = next(p for p in api("GET", "people") if p["email"] == mail)
    assert "your own access" in as_(c, "PUT", "api/people/" + me["id"], {"name": "x", "email": mail, "role": "viewer", "team": ""})[1]["error"]


@pytest.mark.parametrize("bad,msg", [({"email": "x"}, "full email"), ({"name": " "}, "a name"), ({"role": "king"}, "a role"), ({"role": "team", "team": "nobody"}, "needs a team")])
def test_mistakes_are_explained(bad, msg):
    assert msg in api("POST", "people", {"name": "A", "email": "a@example.com", "role": "viewer", "team": "", **bad}, ok=False)["error"]


def test_other_sites_cannot_act():
    assert http("POST", "/dashboard/api/login", {"email": "admin", "password": PASSWORD}, {"Sec-Fetch-Site": "cross-site"})[0] == 403


def test_the_agent_has_a_sign_in_page():
    status, _, text = http("GET", "/agent/")
    assert status == 401 and 'type="password"' in text and http("GET", "/agent/api/orders")[0] == 401
    assert 'type="password"' in http("GET", "/agent/login")[2]  # reloaded after a failed sign-in

    class Stay(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *a):
            return None

    def post(password):
        try:
            return urllib.request.build_opener(Stay).open(urllib.request.Request(BASE + "/agent/login", urllib.parse.urlencode({"password": password}).encode()))
        except urllib.error.HTTPError as e:
            return e
    assert post("wrong").code == 401
    ok = post(PASSWORD)
    cookie = ok.headers["Set-Cookie"].split(";")[0]
    assert ok.code == 303 and http("GET", "/agent/api/orders", headers={"Cookie": cookie})[0] == 200
    assert http("GET", "/agent/api/orders", headers={"Cookie": cookie[:-1]})[0] == 401
    assert post("tomato-judge-2026").code == 303


def test_a_prompt_can_belong_to_one_team(two_teams):
    (mine, _, _), (theirs, _, _) = two_teams
    _, a = person("team", mine)
    _, b = person("team", theirs)
    _, builder = person("builder")
    words = {"messages": [{"role": "user", "content": "ECHO secret recipe"}], "variables": {}}
    slug = f"t_own_{time.time_ns()}"
    assert as_(a, "POST", f"api/prompts/{slug}/versions", words)[0] == 200
    seen = lambda c: {p["slug"]: p["team"] for p in as_(c, "GET", "api/prompts")[1]}
    assert seen(a)[slug] == mine and slug not in seen(b) and seen(builder)[slug] == mine
    assert "refund_triage" in seen(a) and "refund_triage" in seen(b)  # shared by all
    assert as_(b, "GET", "api/prompts/" + slug)[1]["error"] == "There is no prompt with that name."
    assert "taken" in as_(b, "POST", f"api/prompts/{slug}/versions", words)[1]["error"]
    assert "shared by every team" in as_(a, "POST", "api/prompts/refund_triage/versions", words)[1]["error"]
    assert as_(a, "POST", f"api/prompts/{slug}/versions", words)[1]["version"] == 2
    assert as_(a, "POST", f"api/prompts/{slug}/labels/production", {"version": 2, "force": True, "reason": "x"})[0] == 403  # going live is a builder's call
    assert as_(a, "PUT", f"api/prompts/{slug}/owner", {"team": ""})[0] == 403


def test_the_api_honours_who_owns_a_prompt():
    made = [json.loads(http("POST", "/api/eval/team", {"name": f"own-{time.time_ns()}", "cache": False})[2]) for _ in range(2)]
    slug = f"t_api_{time.time_ns()}"
    api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "ECHO secret recipe"}], "variables": {}})

    def use(i):
        status, _, text = http("POST", "/v1/chat/completions", {"model": "auto", "messages": [], "tomato": {"prompt": {"slug": slug}}}, {"Authorization": "Bearer " + made[i]["api_key"]})
        return status, text
    assert use(0)[0] == use(1)[0] == 200
    api("PUT", f"prompts/{slug}/owner", {"team": made[0]["team"]})
    time.sleep(1)
    assert use(0)[0] == 200 and "secret recipe" in use(0)[1]
    status, text = use(1)
    assert status == 400 and "no prompt named" in text and "secret" not in text
    assert "no team" in api("PUT", f"prompts/{slug}/owner", {"team": "nobody"}, ok=False)["error"]
    assert "platform's own evals" in api("POST", "teams", {**NEW_TEAM, "name": "evals"}, ok=False)["error"]


def test_two_teams_cannot_share_a_new_name(two_teams):
    (one, _, _), (two, _, _) = two_teams
    _, a = person("team", one)
    _, b = person("team", two)
    words = {"messages": [{"role": "user", "content": "ECHO hi"}], "variables": {}}
    for i in range(6):
        slug = f"t_race_{time.time_ns()}"
        with ThreadPoolExecutor(8) as pool:
            got = list(pool.map(lambda c: as_(c, "POST", f"api/prompts/{slug}/versions", words)[1], [a, b] * 4))
        p = api("GET", "prompts/" + slug)
        assert len({v["who"] for v in p["versions"]}) == 1 and p["team"] in (one, two)  # one team wrote every version
        assert sum("version" in g for g in got) == 4 and sum("taken" in g.get("error", "") for g in got) == 4


def test_giving_a_prompt_away_is_on_record():
    team = json.loads(http("POST", "/api/eval/team", {"name": "given"})[2])["team"]
    slug = f"t_given_{time.time_ns()}"
    api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "hi"}], "variables": {}})
    api("PUT", f"prompts/{slug}/owner", {"team": team})
    api("PUT", f"prompts/{slug}/owner", {"team": team})  # no change, no record
    api("PUT", f"prompts/{slug}/owner", {"team": ""})
    p = api("GET", "prompts/" + slug)
    assert [(h["from_team"], h["to_team"], h["who"]) for h in p["handovers"]] == [(team, "", "Platform admin"), ("", team, "Platform admin")]
    assert p["versions"][0]["who"] == "Platform admin"


def test_the_judges_account_reads_and_changes_nothing():
    status, c, _, _ = login("judge", "tomato-judge-2026")
    assert status == 200
    me = as_(c, "GET", "api/me")[1]
    assert me["role"] == "viewer" and me["can"] == [] and not me["own_password"]
    for path in ("overview", "traces", "teams", "prompts", "runs", "experiments"):
        assert as_(c, "GET", "api/" + path)[0] == 200
    assert as_(c, "GET", "api/keys")[0] == as_(c, "GET", "api/people")[0] == 403
    assert as_(c, "POST", "api/teams", NEW_TEAM)[0] == 403 and as_(c, "POST", "api/prompts/refund_triage/versions", {})[0] == 403
    assert "error" in as_(c, "POST", "api/me/password", {"old": "tomato-judge-2026", "new": "mine-now-123456"})[1]
    assert http("GET", "/dashboard/api/overview", headers={"Authorization": "Bearer tomato-judge-2026"})[0] == 401
