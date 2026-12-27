"""Prompt registry, evals and promotion. Needs CONSOLE_PASSWORD and mockllm."""
import base64
import json
import os
import time
import uuid
from concurrent.futures import ThreadPoolExecutor

import openai
import pytest

from conftest import client, http, new_team

MOCK, PASSWORD = os.environ.get("MOCK_URL"), os.environ.get("CONSOLE_PASSWORD")
pytestmark = pytest.mark.skipif(not (MOCK and PASSWORD), reason="CONSOLE_PASSWORD not set")
AUTH = {"Authorization": "Basic " + base64.b64encode(f"x:{PASSWORD}".encode()).decode()}


def api(method, path, body=None, ok=True, **headers):
    status, _, text = http(method, "/dashboard/api/" + path, body, {**AUTH, **headers})
    assert not ok or status == 200, text
    return json.loads(text) if text else status


def add(slug, text, variables=None, **kw):
    return api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": text}], "variables": variables or {}, **kw})["version"]


@pytest.fixture(scope="module")
def ai():
    return client(new_team(rpm=5000))


@pytest.fixture
def slug():
    return "t_" + uuid.uuid4().hex[:8]


def test_the_agents_prompt_is_the_one_for_its_tools():
    p = api("GET", "prompts/refund_agent")
    text = json.dumps(p["versions"][0] if p["versions"][0]["version"] == 2 else p["versions"][1])
    assert p["labels"][0]["version"] == 2 and "lookup_order" in text and "check_refund_eligibility" in text and "get_order " not in text
    came = next(m for m in p["moves"] if m["to_version"] == 2)
    assert came["forced"] and came["who"] == "" and "release" in came["reason"]  # on record as made without an eval


def test_the_bare_address_says_what_there_is():
    status, _, page = http("GET", "/")
    assert status == 200 and "/dashboard/" in page and "/v1/chat/completions" in page
    assert "tomato-judge-2026" in page and PASSWORD not in page  # only the one that is meant to be published
    if http("GET", "/agent/healthz")[0] == 200:  # everything can be found from this one address
        assert 'href="/agent/"' in page and api("GET", "me")["agent"] == "/agent/"
    assert http("GET", "/nope")[0] == 404


def use(ai, slug, **ref):
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=[], extra_body={"tomato": {"prompt": {"slug": slug, **ref}}})
    return r.headers["x-tomato-prompt"], r.parse().choices[0].message.content


def test_render_labels_and_pins(ai, slug):
    assert add(slug, "ECHO one {{name}} {{n}}", {"name": "string", "n": "number"}) == 1
    v = {"name": "Asha", "n": 2}
    assert use(ai, slug, variables=v) == (f"{slug}@1 (production)", "one Asha 2")
    assert add(slug, "ECHO two {{name}} {{n}}", {"name": "string", "n": "number"}) == 2
    assert use(ai, slug, variables=v)[1] == "one Asha 2"  # saved, not live
    assert use(ai, slug, version=2, variables=v) == (f"{slug}@2", "two Asha 2")
    api("POST", f"prompts/{slug}/labels/staging", {"version": 2})
    assert use(ai, slug, label="staging", variables=v)[1] == "two Asha 2"


@pytest.mark.parametrize("ref,msg", [({"variables": {}}, "missing"), ({"variables": {"name": 5}}, "must be a string"), ({"variables": {"name": "a", "z": 1}}, "unknown variable"),
                                     ({"version": 9, "variables": {"name": "a"}}, "no version 9"), ({"label": "nope", "variables": {"name": "a"}}, "labelled")])
def test_bad_references_are_explained(ai, ref, msg):
    s = "t_fixed_errors"
    if not any(p["slug"] == s for p in api("GET", "prompts")):
        add(s, "Hi {{name}}", {"name": "string"})
    with pytest.raises(openai.BadRequestError, match=msg):
        use(ai, s, **ref)


def test_variables_are_redacted_too(ai, slug):
    add(slug, "ECHO call {{phone}}", {"phone": "string"})
    assert use(ai, slug, variables={"phone": "9876543210"})[1] == "call [PHONE_1]"


def test_a_saved_prompt_works_at_once_on_every_gateway(ai):
    for i in range(15):
        s = "t_" + uuid.uuid4().hex[:8]
        add(s, f"ECHO now {i}")
        assert [use(ai, s)[1] for _ in range(2)] == [f"now {i}"] * 2  # one request to each replica


def test_bad_prompts_are_refused(slug):
    out = api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "{{x}}"}], "variables": {}}, ok=False)
    assert "not in the list of variables" in out["error"]


def test_going_live_reaches_every_gateway_within_a_second(ai, slug):
    add(slug, "ECHO old")
    add(slug, "ECHO new")
    assert "Run an eval" in api("POST", f"prompts/{slug}/labels/production", {"version": 2}, ok=False)["error"]
    assert "Say why" in api("POST", f"prompts/{slug}/labels/production", {"version": 2, "force": True}, ok=False)["error"]
    api("POST", f"prompts/{slug}/labels/production", {"version": 2, "force": True, "reason": "test"})
    start = time.time()
    streak = 0
    while streak < 10:  # requests alternate between the replicas
        streak = streak + 1 if use(ai, slug)[1] == "new" else 0
        assert time.time() - start < 1.5
    api("POST", f"prompts/{slug}/labels/production", {"version": 1, "reason": "roll back"})
    time.sleep(0.5)
    assert {use(ai, slug)[1] for _ in range(6)} == {"old"}
    moves = api("GET", f"prompts/{slug}")["moves"]
    assert [(m["from_version"], m["to_version"], m["forced"]) for m in moves] == [(2, 1, False), (1, 2, True), (None, 1, False)]


def test_other_sites_cannot_act(slug):
    status, _, _ = http("POST", f"/dashboard/api/prompts/{slug}/versions", {"messages": [{"role": "user", "content": "x"}], "variables": {}}, {**AUTH, "Sec-Fetch-Site": "cross-site"})
    assert status == 403


def finish(run, seconds=40):
    end = time.time() + seconds
    while True:
        r = api("GET", "runs/" + run)
        if r["status"] not in ("queued", "running"):
            return r
        assert time.time() < end, r["status"]
        time.sleep(0.3)


def test_eval_compares_and_gates(ai, slug):
    # Version 1 answers with the wrong word on half the cases; version 2 is always right.
    add(slug, "ECHO {{first}}", {"first": "string"})
    add(slug, "ECHO right {{first}}", {"first": "string"})
    add(slug, "ECHO wrong {{first}}", {"first": "string"})
    api("PUT", f"datasets/{slug}", [{"variables": {"first": "right" if i % 2 else "other"}, "expected": "right", "match": "contains"} for i in range(20)])
    models = ["gpt-6-luna", "openai/gpt-oss-20b"]
    run = api("POST", "runs", {"slug": slug, "versions": [1, 2, 3], "models": models, "dataset": slug})["id"]
    r = finish(run)
    assert r["status"] == "done", r["error"]
    acc = {(c["version"], c["model"]): c["accuracy"] for c in r["summary"]["cells"]}
    assert acc == {(1, m): 0.5 for m in models} | {(2, m): 1 for m in models} | {(3, m): 0.5 for m in models}
    assert all(c["p95_ms"] > 0 and c["cost_per_1000"] > 0 and not c["errors"] for c in r["summary"]["cells"])
    two = r["summary"]["compares"][0]
    assert (two["better"], two["worse"], two["pairs"]) == (20, 0, 40) and two["p_better"] > 0.99 and two["low"] > 0
    assert r["gates"]["2"] == "" and "too weak" in r["gates"]["3"]
    assert "too weak" in api("POST", f"prompts/{slug}/labels/production", {"version": 3, "run_id": run}, ok=False)["error"]
    api("POST", f"prompts/{slug}/labels/production", {"version": 2, "run_id": run})
    assert api("GET", f"prompts/{slug}")["moves"][0]["run_id"] == run
    # Every call is a trace of the evals team, on exactly the model asked for.
    x = r["results"][0]
    for _ in range(20):
        t = api("GET", "traces/" + x["request_id"], ok=False)
        if "team" in t:
            break
        time.sleep(0.2)
    assert t["team"] == "evals" and t["model"] == x["model"] and t["prompt"].startswith(slug + "@")


def test_an_outage_is_not_a_wrong_answer(slug):
    add(slug, "ECHO right")
    add(slug, "ECHO right!")
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": "right"}] * 2)
    http("POST", "/_mode", {"provider": "together", "mode": "401"}, base=MOCK)
    try:
        run = api("POST", "runs", {"slug": slug, "versions": [1, 2], "models": ["MiniMaxAI/MiniMax-M3.1-Flash"], "dataset": slug})["id"]
        time.sleep(3)
        api("POST", f"runs/{run}/cancel", {})
        assert finish(run)["status"] == "cancelled"
        http("POST", "/_mode", {"provider": "together", "mode": "ok"}, base=MOCK)
        assert not [x for x in api("GET", "runs/" + run)["results"] if x["error"] == "" and not x["correct"]]
    finally:
        http("POST", "/_mode", {"provider": "*"}, base=MOCK)


def test_the_example_is_there():
    p = api("GET", "prompts/refund_triage")
    assert len(p["versions"]) >= 2 and any(d["name"] == "refund_cases" and d["size"] == 20 for d in api("GET", "datasets"))
    assert p["scores"]["dataset"] == "refund_cases_hard"  # chosen where nothing was
    api("PUT", "prompts/refund_triage/tests", {"dataset": ""})
    assert not api("GET", "prompts/refund_triage")["scores"]["dataset"]
    assert "Choose the test cases" in api("POST", "prompts/refund_triage/score", {}, ok=False)["error"]
    api("PUT", "prompts/refund_triage/tests", {"dataset": "refund_cases_hard"})
    for slug in ("support_routing", "review_insights", "order_status_reply"):
        assert api("GET", "prompts/" + slug)["scores"]["dataset"]


def test_cases_that_prove_nothing_are_refused(slug):
    for bad in ({"expected": ""}, {"expected": {}}, {"variables": {}}, {"expected": "x", "match": "fuzzy"}):
        assert "Item 1" in api("PUT", f"datasets/{slug}", [{"variables": {}, **bad}], ok=False)["error"]
    items = [{"variables": {}, "expected": "x"}]
    assert api("PUT", f"datasets/{slug}", items)["revision"] == 1
    assert api("PUT", f"datasets/{slug}", items)["revision"] == 1  # nothing changed
    assert api("PUT", f"datasets/{slug}", items * 2)["revision"] == 2


def at_once(*jobs):
    with ThreadPoolExecutor(len(jobs)) as pool:
        return [f.result() for f in [pool.submit(j) for j in jobs]]


def test_two_promotions_cannot_use_the_same_evidence(slug):
    for word in ("wrong", "right", "right"):
        add(slug, "ECHO " + word)
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": "right"}] * 20)
    run = api("POST", "runs", {"slug": slug, "versions": [1, 2, 3], "models": ["openai/gpt-oss-20b"], "dataset": slug})["id"]
    assert finish(run)["gates"] == {"2": "", "3": ""}
    got = at_once(*[lambda v=v: api("POST", f"prompts/{slug}/labels/production", {"version": v, "run_id": run}, ok=False) for v in (2, 3)])
    lost = [g["error"] for g in got if "error" in g]
    # Whichever went second was judged against version 1, which is no longer live. Moving
    # back from 3 to 2 is a roll-back, which needs no evidence.
    assert len(lost) == 1 and "which is live now" in lost[0] or not lost and api("GET", f"prompts/{slug}")["moves"][0]["to_version"] == 2


def test_only_one_experiment_of_a_kind_even_at_once():
    team = json.loads(http("POST", "/api/eval/team", {"name": "exp"})[2])["team"]
    names = [f"race-{uuid.uuid4().hex[:8]}" for _ in range(8)]
    got = at_once(*[lambda n=n: api("POST", "experiments", {"name": n, "kind": "ab", "team": team, "model": "openai/gpt-oss-20b", "percent": 50}, ok=False) for n in names])
    won = [g["name"] for g in got if "name" in g]
    assert len(won) == 1 and all("already running" in g["error"] for g in got if "error" in g)
    api("POST", f"experiments/{won[0]}/stop", {})


def scored(slug, version, models, seconds=40):
    for _ in range(seconds * 4):
        rows = [r for r in api("GET", f"prompts/{slug}")["scores"]["rows"] if r["version"] == version]
        if {r["model"] for r in rows} >= set(models):
            return {r["model"]: r for r in rows}
        time.sleep(0.25)
    raise AssertionError("not scored")


def test_scores_decide_which_model_a_prompt_gets(ai, slug):
    # Models answer with their own name, so the test cases can favour one of them.
    add(slug, "Who are you?")
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": "gemini-3.1-flash-lite", "match": "contains"}] * 20)
    api("PUT", f"prompts/{slug}/tests", {"dataset": slug})
    plain = ai.chat.completions.with_raw_response.create(model="auto", messages=[], extra_body={"tomato": {"prompt": {"slug": slug}, "policy": "cheapest"}})
    assert plain.headers["x-tomato-model"] != "gemini-3.1-flash-lite" and "x-tomato-ranked-by" not in plain.headers
    run = api("POST", f"prompts/{slug}/score", {})["id"]
    done = finish(run, 60)
    assert done["status"] == "done" and len(done["models"]) >= 10
    rows = scored(slug, 1, ["gemini-3.1-flash-lite", "openai/gpt-oss-20b"])
    assert (rows["gemini-3.1-flash-lite"]["correct"], rows["openai/gpt-oss-20b"]["correct"]) == (20, 0) and rows["gemini-3.1-flash-lite"]["cost"] > 0
    time.sleep(1)
    # Advice comes from the same tests. It is shown, and changes nothing.
    advice = api("GET", f"prompts/{slug}")["advice"]
    tests = advice["tests"]
    best = next(o for o in tests["opinions"] if o["model"] == "gemini-3.1-flash-lite")
    assert tests["use"] == tests["best"] == "gemini-3.1-flash-lite" and best["low"] < best["share"] == best["high"] == 1 and best["near"] > 0.99 and tests["cases"] == 20
    assert all((o["better"], o["worse"], o["near"]) == (0, 20, 0) for o in tests["opinions"] if o is not best)
    assert sum(u["requests"] for u in advice["used"]) == 1 and advice["callers"] == []  # the first one above; the tests' own calls are nobody's requests
    for policy in ("cheapest", "fastest", "best"):
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=[], extra_body={"tomato": {"prompt": {"slug": slug}, "policy": policy}})
        assert r.headers["x-tomato-model"] == "gemini-3.1-flash-lite" and r.headers["x-tomato-ranked-by"] == "evals" and r.headers["x-tomato-policy"] == policy
    # A caller who hates the answers is heard, and does not change what the tests say.
    for _ in range(3):
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=[], extra_body={"tomato": {"prompt": {"slug": slug}, "conversation_id": "angry"}})
        ai.post("/feedback", body={"request_id": r.headers["x-request-id"], "score": 0}, cast_to=object)
    for _ in range(30):
        after = api("GET", f"prompts/{slug}")["advice"]
        if after["callers"] and sum(u["requests"] for u in after["used"]) == 7:
            break
        time.sleep(0.3)
    heard = after["callers"][0]
    assert (heard["model"], heard["callers"], heard["score"]) == ("gemini-3.1-flash-lite", 1, 0) and after["tests"] == tests
    assert after["then"]["cost"] == pytest.approx(after["now"]["cost"], rel=0.5) and after["now"]["requests"] == 7
    # Without the prompt, nothing has changed.
    r = ai.chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": "Who are you?"}])
    assert r.headers["x-tomato-model"] == plain.headers["x-tomato-model"] and "x-tomato-ranked-by" not in r.headers


def test_a_new_version_is_tested_by_itself(slug):
    first = api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "ECHO wrong"}], "variables": {}})
    assert first["run"] == "" and "No test cases" in first["not_tested"]
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": "right"}] * 20)
    api("PUT", f"prompts/{slug}/tests", {"dataset": slug})
    second = api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "ECHO right"}], "variables": {}})
    run = finish(second["run"])
    alone = api("GET", f"prompts/{slug}")["advice"]["tests"]  # version 1 is live, and was never right
    assert alone["cases"] == 20 and all(o["share"] == 0 for o in alone["opinions"])
    assert run["automatic"] and run["versions"] == [1, 2] and len(run["models"]) == 2 and run["gates"]["2"] == ""
    api("POST", f"prompts/{slug}/labels/production", {"version": 2, "run_id": second["run"]})
    third = api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "ECHO right!"}], "variables": {}})
    again = finish(third["run"])
    old = {(x["item"], x["model"]): x["request_id"] for x in run["results"] if x["version"] == 2}
    kept = [x for x in again["results"] if x["version"] == 2]
    assert again["models"] == run["models"] and kept and all(old[x["item"], x["model"]] == x["request_id"] for x in kept)  # not asked twice


def test_broken_json_still_costs_money(slug):
    form = {"type": "json_schema", "json_schema": {"name": "x", "schema": {"type": "object", "properties": {"never": {"type": "string"}}, "required": ["never"]}}}
    api("POST", f"prompts/{slug}/versions", {"messages": [{"role": "user", "content": "hi"}], "variables": {}, "response_format": form})
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": {"never": "x"}}] * 20)
    run = api("POST", "runs", {"slug": slug, "versions": [1], "models": ["openai/gpt-oss-20b"], "dataset": slug})["id"]
    assert finish(run)["status"] == "done"
    row = scored(slug, 1, ["openai/gpt-oss-20b"])["openai/gpt-oss-20b"]
    assert (row["cases"], row["correct"], row["bad_json"]) == (20, 0, 20) and row["cost"] > 0


def test_cases_can_ask_for_more_than_an_exact_answer(slug):
    add(slug, "ECHO Your refund of {{n}} rupees is coming", {"n": "number"})
    case = lambda n, want, **kw: {"variables": {"n": n}, "expected": want, **kw}
    api("PUT", f"datasets/{slug}", [case(420, {"$contains": ["refund", "420"], "$max_words": 8}, notes={"from": "Asha"}), case(5, {"$not_contains": "refund"}), case(7, {"$matches": "[0-9] rupees"}), case(9, {"$any": ["sorry", "coming"]})])
    run = finish(api("POST", "runs", {"slug": slug, "versions": [1], "models": ["openai/gpt-oss-20b"], "dataset": slug})["id"])
    assert [x["correct"] for x in run["results"]] == [True, False, True, True]
    assert "Item 1" in api("PUT", f"datasets/{slug}", [case(1, {"$containz": "x"})], ok=False)["error"]


def test_cases_that_do_not_fit_the_prompt_cost_no_calls(slug):
    add(slug, "Hi {{name}}", {"name": "string"})
    start = lambda: api("POST", "runs", {"slug": slug, "versions": [1], "models": ["openai/gpt-oss-20b"], "dataset": slug}, ok=False)["error"]
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": "x"}])
    assert "Case 1 has no name" in start()
    api("PUT", f"datasets/{slug}", [{"variables": {"name": "a", "city": "Pune"}, "expected": "x"}])
    assert "gives city" in start() and "note" in start()


def test_a_model_without_quota_does_not_hold_up_the_queue(slug):
    add(slug, "ECHO right")
    api("PUT", f"datasets/{slug}", [{"variables": {}, "expected": "right"}] * 10)
    http("POST", "/_mode", {"provider": "together", "mode": "429"}, base=MOCK)
    try:
        run = api("POST", "runs", {"slug": slug, "versions": [1], "models": ["MiniMaxAI/MiniMax-M3.1-Flash", "openai/gpt-oss-20b"], "dataset": slug})["id"]
        r = finish(run, 110)  # one case is tried for about a minute, the other nine once
    finally:
        http("POST", "/_mode", {"provider": "*"}, base=MOCK)
    assert {(x["model"][:6], x["correct"], bool(x["error"])) for x in r["results"]} == {("openai", True, False), ("MiniMa", False, True)}
