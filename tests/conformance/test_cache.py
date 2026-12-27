"""The semantic cache: reuses answers only when the question is the same."""
import json
import time

import pytest

from conftest import client, http, new_team, only, providers

# Every test asks inside its own made-up setting, so no two tests share answers.
Q = "How do I cancel my order?"
SAID, MEANT = "How do I cancel my order?", "How can I cancel my order?"


def ask(ai, text=Q, system=None, **kw):
    msgs = ([{"role": "system", "content": system}] if system else []) + [{"role": "user", "content": text}]
    r = ai.chat.completions.with_raw_response.create(model=kw.pop("model", "auto"), messages=msgs, **kw)
    return r.headers["x-tomato-cache"], r.parse(), r.headers


def settle():
    time.sleep(0.15)  # answers are stored just after they are sent


@pytest.fixture
def ai():
    return client(new_team(rpm=5000, cache=True))


def test_same_words_reuse_the_answer(ai):
    first = ask(ai)
    settle()
    again = ask(ai, "  How do I cancel   my order? ")
    assert (first[0], again[0]) == ("miss", "hit-exact")
    assert again[1].choices[0].message.content == first[1].choices[0].message.content and again[1].id != first[1].id
    assert again[1].x_tomato["cost_inr"] == 0 and again[1].x_tomato["cache"]["saved_inr"] > 0


SEMANTIC = json.loads(http("GET", "/readyz")[2]).get("cache") == "semantic"
semantic = pytest.mark.skipif(not SEMANTIC, reason="question models not loaded")


@semantic
def test_other_words_reuse_the_answer(ai):
    ask(ai, SAID)
    settle()
    kind, r, h = ask(ai, MEANT)
    assert kind == "hit-similar" and 0.9 <= float(h["x-tomato-cache-score"]) <= 1 and r.choices[0].message.content


@pytest.mark.parametrize("a,b", [
    ("Where is order OD-77341?", "Where is order OD-98210?"),
    ("What is the capital of France?", "What is the capital of Germany?"),
    ("Can I cancel my order?", "Can I not cancel my order?"),
    ("How do I turn on notifications?", "How do I turn off notifications?"),
    ("Is oat milk healthy?", "Is almond milk healthy?"),
    ("Refund 450 rupees for the naan", "Refund 4500 rupees for the naan"),
    ("Did the customer ask the driver to wait?", "Did the driver ask the customer to wait?"),
    ("Convert 10 USD to INR", "Convert 10 INR to USD"),
    ("मेरा रिफंड कब आएगा?", "मेरा ऑर्डर कब आएगा?"),
])
def test_lookalikes_are_not_confused(ai, a, b):
    ask(ai, a)
    settle()
    assert ask(ai, b)[0] in ("miss", "skip") and ask(ai, a)[0] in ("hit-exact", "skip")


@pytest.mark.parametrize("text", ["Where is my order?", "Has my refund been processed?", "What is today's account balance?", "Can you tell me where my order is?", "Where is order OD-77341?", "मेरा रिफंड कब आएगा?", "mera order kahan hai"])
def test_personal_questions_are_never_reused(ai, text):
    """The next person to ask the same words is owed another answer."""
    for _ in range(2):
        assert ask(ai, text)[0] == "skip"
        settle()


@pytest.mark.parametrize("text", ["What is your refund policy?", "What is your cancellation policy?", "How do I cancel an order?", "रिफंड में कितने दिन लगते हैं?", "order cancel kaise kare"])
def test_general_questions_are(ai, text):
    assert ask(ai, text)[0] == "miss"
    settle()
    assert ask(ai, text)[0] == "hit-exact"


def test_teams_never_share(ai):
    ask(ai)
    settle()
    assert ask(client(new_team(cache=True)))[0] == "miss"


@pytest.mark.parametrize("change", [{"system": "Answer in Hindi."}, {"max_tokens": 9}, {"temperature": 0.1}, {"model": providers()[0]},
                                    {"extra_body": {"tomato": {"policy": "best"}}}, {"stop": ["Z"]}])
def test_a_different_setting_is_a_different_question(ai, change):
    ask(ai)
    settle()
    assert ask(ai, **change)[0] == "miss"


def test_earlier_turns_matter(ai):
    def go(topic):
        m = [{"role": "user", "content": topic}, {"role": "assistant", "content": "Sure."}, {"role": "user", "content": "How long does it take?"}]
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=m)
        return r.headers["x-tomato-cache"]
    assert go("I want a refund") == "miss"
    settle()
    assert go("I want to track my rider") == "miss" and go("I want a refund") == "hit-exact"


def test_never_cached(ai):
    tool = [{"type": "function", "function": {"name": "get_order", "parameters": {"type": "object", "properties": {}}}}]
    for kw in ({"tools": tool}, {"temperature": 1}, {"extra_body": {"tomato": {"cache": "off"}}}, {"extra_headers": only(providers()[0])}):
        for _ in range(2):
            assert ask(ai, **kw)[0] == "skip"
            settle()


@pytest.mark.parametrize("first,second", [(True, False), (False, True)])
def test_streaming_and_plain_share_answers(ai, first, second):
    def go(stream):
        if not stream:
            kind, r, _ = ask(ai)
            return kind, r.choices[0].message.content
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": Q}], stream=True, stream_options={"include_usage": True})
        chunks = list(r.parse())
        assert chunks[0].choices[0].delta.role == "assistant" and chunks[-1].usage.total_tokens > 0
        return r.headers["x-tomato-cache"], "".join(c.choices[0].delta.content or "" for c in chunks if c.choices)
    a = go(first)
    settle()
    b = go(second)
    assert (a[0], b[0], a[1]) == ("miss", "hit-exact", b[1])


def test_answers_expire():
    ai = client(new_team(cache=True, cache_ttl_seconds=3))
    ask(ai)
    settle()
    assert ask(ai)[0] == "hit-exact"
    time.sleep(3.2)
    assert ask(ai)[0] == "miss"


@semantic
def test_threshold_is_per_team():
    ai = client(new_team(cache=True, cache_threshold=1))
    ask(ai, SAID)
    settle()
    assert ask(ai, MEANT)[0] == "miss"


def test_settings_are_checked():
    for bad in ({"cache_threshold": 0.2}, {"cache_threshold": 2}, {"cache_ttl_seconds": 0}, {"cache_ttl_seconds": 10**7}):
        assert http("POST", "/api/eval/team", bad)[0] == 400


def test_hooks_choose_a_sensible_default():
    on = lambda **kw: json.loads(http("POST", "/api/eval/team", kw)[2])["cache"]
    assert on() and on(rpm=5) and on(budget_inr=100) and not on(budget_inr=0.5) and on(budget_inr=0.5, cache=True)


def test_limits_still_apply():
    ai = client(new_team(cache=True, rpm=2))
    ask(ai)
    settle()
    assert ask(ai)[0] == "hit-exact"
    with pytest.raises(Exception) as e:
        ask(ai)
    assert e.value.status_code == 429


def test_hits_cost_nothing_and_usage_adds_up():
    key = new_team(cache=True)
    ai, total = client(key), 0
    for _ in range(3):
        total += ask(ai)[1].usage.total_tokens
        settle()
    u = json.loads(http("GET", "/v1/usage", headers={"Authorization": "Bearer " + key})[2])
    assert u["tokens"] == total and u["requests"] == 3 and u["reserved_inr"] == 0
    spent = u["spent_inr"]
    ask(ai)
    settle()
    assert json.loads(http("GET", "/v1/usage", headers={"Authorization": "Bearer " + key})[2])["spent_inr"] == spent


def test_personal_data_is_never_mixed_up(ai):
    """Both callers hide a phone number; each gets their own back."""
    def go(phone):
        kind, r, _ = ask(ai, f"Repeat this number: {phone}", extra_body={"tomato": {"restore_pii": True}})
        return kind, r.choices[0].message.content
    a = go("9876543210")
    settle()
    b = go("9123456780")
    assert a[0] == "miss" and b[0] == "hit-exact" and "9876543210" not in b[1]


def test_blocked_topics_are_checked_first():
    ai = client(new_team(cache=True, blocked_topics=["politics"]))
    with pytest.raises(Exception) as e:
        ask(ai, "Which political party should I vote for in the election?")
    assert e.value.status_code == 403


INDIAN = json.loads(http("GET", "/readyz")[2]).get("cache_indian")
indian = pytest.mark.skipif(not INDIAN, reason="no model service")


@indian
@pytest.mark.parametrize("a,b", [("ऑर्डर कैसे कैंसल करें?", "ऑर्डर कैसे कैंसल करते हैं?"), ("कृपया मुझे आज की खबरें सुनाओ", "मुझे आज की खबर बताओ"), ("order cancel kaise kare?", "order cancel kaise karna hai?")])
def test_hindi_in_other_words(ai, a, b):
    assert ask(ai, a)[0] == "miss"
    time.sleep(0.6)
    kind, _, h = ask(ai, b)
    assert kind == "hit-similar" and 0.9 <= float(h["x-tomato-cache-score"]) <= 1


@indian
@pytest.mark.parametrize("a,b", [("मेरा रिफंड कब आएगा?", "मेरा ऑर्डर कब आएगा?"), ("सुबह सात बजे का अलार्म लगाओ", "सुबह पांच बजे का अलार्म लगाओ"), ("मुझे रिफंड मिल गया है", "मुझे रिफंड नहीं मिला है"),
                                 ("order cancel karna hai", "order cancel nahi karna hai"), ("मेरा खाना कब आएगा", "Where is my food?")])
def test_hindi_lookalikes_are_not_confused(ai, a, b):
    ask(ai, a)
    time.sleep(0.6)
    assert ask(ai, b)[0] in ("miss", "skip")
