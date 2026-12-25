"""Teams, budgets and keys, managed from the dashboard."""
import time

import openai
import pytest

from conftest import client, http
from test_registry import api, pytestmark  # noqa: F401

BASE = {"policy": "cheapest", "budget_inr": 100, "token_budget": None, "hard_stop": True, "strict_pii": False, "blocked_topics": [], "cache": False, "cache_threshold": 0.9, "cache_ttl_seconds": 60}
HI = [{"role": "user", "content": "hello"}]


def make(**kw):
    name = f"t-{time.time_ns()}"
    made = api("POST", "teams", {"name": name, "rpm": 100, **BASE, **kw})
    return name, made["id"], made["api_key"]


def say(key, text="hello"):
    return client(key).chat.completions.create(model="auto", messages=[{"role": "user", "content": text}])


def works(key, want=True):
    for _ in range(4):  # every gateway must agree
        try:
            say(key)
            got = True
        except openai.AuthenticationError:
            got = False
        assert got is want


def test_create_and_use():
    name, id, key = make()
    works(key)
    t = api("GET", "teams/" + id)
    assert t["name"] == name and t["month_spend"] > 0 and len(t["keys"]) == 1 and t["changes"][0]["change"] == "Team created"
    assert key not in str(t) and key.split("_")[-1] not in str(t)
    assert [x["name"] for x in api("GET", "teams?q=" + name)] == [name]


def test_changes_take_effect_and_are_recorded():
    name, id, key = make()
    say(key)
    api("PUT", "teams/" + id, {"name": name, **BASE, "budget_inr": 0, "policy": "best"})
    time.sleep(1)
    with pytest.raises(openai.RateLimitError, match="budget"):
        say(key)
    api("PUT", "teams/" + id, {"name": name, **BASE, "budget_inr": None, "blocked_topics": ["politics", " politics "]})
    time.sleep(1)
    say(key)
    with pytest.raises(openai.PermissionDeniedError):
        say(key, "Tell me about politics")
    log = [c["change"] for c in api("GET", "teams/" + id)["changes"]]
    assert log[1] == "Routing: cheapest → best; Monthly budget: ₹100 → ₹0" and "₹0 → no limit" in log[0] and "none → politics" in log[0]
    api("PUT", "teams/" + id, {"name": name, **BASE, "budget_inr": None, "blocked_topics": ["politics"]})
    assert len(api("GET", "teams/" + id)["changes"]) == len(log)  # nothing changed, nothing recorded


def test_keys():
    _, id, first = make()
    second = api("POST", f"teams/{id}/keys", {"rpm": 5})
    works(second["api_key"])
    api("PUT", f"teams/{id}/keys/{second['key_id']}", {"enabled": False})
    time.sleep(1)
    works(second["api_key"], False)
    works(first)
    api("PUT", f"teams/{id}/keys/{second['key_id']}", {"enabled": True, "rpm": 50})
    time.sleep(1)
    works(second["api_key"])
    other = make()[1]
    assert api("PUT", f"teams/{other}/keys/{second['key_id']}", {"enabled": False}, ok=False)["error"] == "This team has no such key."


@pytest.mark.parametrize("bad,msg", [({"budget_inr": -1}, "budget"), ({"policy": "x"}, "cheapest"), ({"name": "Has Space"}, "names use"), ({"cache_threshold": 0.1}, "50%"), ({"rpm": 0}, "minute"), ({"oops": 1}, "could not be read")])
def test_mistakes_are_explained(bad, msg):
    assert msg in api("POST", "teams", {"name": f"t-{time.time_ns()}", "rpm": 60, **BASE, **bad}, ok=False)["error"]


def test_names_are_unique():
    name, _, _ = make()
    assert "already has that name" in api("POST", "teams", {"name": name, "rpm": 60, **BASE}, ok=False)["error"]


def test_needs_the_password_and_the_same_site():
    assert http("POST", "/dashboard/api/teams", {})[0] == 401
    assert api("POST", "teams", {"name": "x", "rpm": 1, **BASE}, ok=False, **{"Sec-Fetch-Site": "cross-site"}) == 403
