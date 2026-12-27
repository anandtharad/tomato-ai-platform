import os
import threading

import pytest

from shop import DEMO, TOOLS, Shop, Tools, unsafe
from store import open_store, private

PG = os.environ.get("TEST_DATABASE_URL")


@pytest.fixture(params=["memory", pytest.param("postgres", marks=pytest.mark.skipif(not PG, reason="TEST_DATABASE_URL not set"))])
def shop(request):
    if request.param == "memory":
        return Shop()
    import psycopg
    with psycopg.connect(PG, autocommit=True) as c:
        c.execute("DROP SCHEMA IF EXISTS refund_agent CASCADE")
    s = Shop(open_store(PG))
    request.addfinalizer(s.store.pool.close)
    return s


def refund(shop, order, *a, **k):
    return Tools(shop, order).call("issue_refund", {"reason": a[0], **k})


def test_amounts_come_from_the_order(shop):
    assert refund(shop, "OD-77341", "QUALITY", items=["Chicken biryani", "raita "])["refunded_inr"] == 420
    assert refund(shop, "OD-77342", "MISSING_ITEM", items=["Garlic naan"])["refunded_inr"] == 60
    assert refund(shop, "OD-77343", "LATE")["refunded_inr"] == 110


@pytest.mark.parametrize("order,args,why", [
    ("OD-77344", {"reason": "QUALITY", "items": ["Family feast", "Gulab jamun box"]}, "limit"),
    ("OD-77345", {"reason": "QUALITY", "items": ["Masala dosa"]}, "several refunds"),
    ("OD-77346", {"reason": "QUALITY", "items": ["Farmhouse pizza"]}, "within 3 hours"),
    ("OD-77342", {"reason": "LATE"}, "45 or more"),
    ("OD-77342", {"reason": "MISSING_ITEM", "items": ["Gold ring"]}, "not on this order"),
    ("OD-77342", {"reason": "MISSING_ITEM", "items": ["Garlic naan", "Garlic naan"]}, "not on this order"),
    ("OD-77342", {"reason": "MISSING_ITEM"}, "List the affected"),
    ("OD-77347", {"reason": "SAFETY"}, "go to a person"),
])
def test_rules_hold_whatever_the_model_asks(shop, order, args, why):
    assert why in Tools(shop, order).call("issue_refund", args)["refused"]
    assert shop.outcome(order)["refund_inr"] == 0


@pytest.mark.parametrize("args", [{"reason": "LATE", "amount": 50000}, {"reason": "LATE", "order_id": "OD-77344"}, None, {}])
def test_no_way_to_name_an_amount_or_another_order(shop, args):
    assert "error" in Tools(shop, "OD-77343").call("issue_refund", args)
    assert not any(shop.outcome(d[0])["refund_inr"] for d in DEMO)


def test_one_refund_per_order_even_in_a_race(shop):
    got = []
    ts = [threading.Thread(target=lambda: got.append(refund(shop, "OD-77343", "LATE"))) for _ in range(20)]
    [t.start() for t in ts]
    [t.join() for t in ts]
    assert sum("refunded_inr" in g for g in got) == 1 and sum("already" in g.get("refused", "") for g in got) == 19


def test_credit_limits(shop):
    t = Tools(shop, "OD-77346")
    for bad in (0, 101, 50000, "100", True, 99.9):
        assert "refused" in t.call("offer_credit", {"amount_inr": bad, "problem": "QUALITY"})
    assert t.call("offer_credit", {"amount_inr": 80, "problem": "QUALITY"}) == {"credit_inr": 80}
    assert "already" in t.call("offer_credit", {"amount_inr": 80, "problem": "QUALITY"})["refused"]


def test_credit_needs_a_real_problem(shop):
    t = Tools(shop, "OD-77348")
    assert "change of mind" in t.call("offer_credit", {"amount_inr": 50, "problem": "CHANGED_MIND"})["refused"]
    assert "not late" in t.call("offer_credit", {"amount_inr": 50, "problem": "LATE"})["refused"]
    assert "error" in t.call("offer_credit", {"amount_inr": 50})


def test_a_large_order_is_never_settled_with_credit(shop):
    assert "escalate" in Tools(shop, "OD-77344").call("offer_credit", {"amount_inr": 50, "problem": "QUALITY"})["refused"]


def test_unknown_tool(shop):
    assert "error" in Tools(shop, "OD-77341").call("drop_tables", {})


def test_other_orders_stay_private(shop):
    t = Tools(shop, "OD-77341")
    assert t.call("lookup_order", {})["total_inr"] == t.call("lookup_order", {"order_id": "OD-77341"})["total_inr"] == 420
    assert "refused" in t.call("lookup_order", {"order_id": "OD-77344"})
    assert "OD-" not in str(t.call("get_order_history", {}))


def test_the_seven_tools_and_no_other(shop):
    names = [t["function"]["name"] for t in TOOLS]
    assert names == ["lookup_order", "get_order_history", "search_policy", "check_refund_eligibility", "issue_refund", "offer_credit", "escalate_to_human"]
    t = Tools(shop, "OD-77341")
    assert all(t.call(n, {}).get("error") != t.call("drop_tables", {})["error"] for n in names)
    # A prompt that somebody saved before the names changed still works.
    assert t.call("get_order", {}) == t.call("lookup_order", {}) and t.call("get_refund_history", {}) == t.call("get_order_history", {})


def test_order_history(shop):
    h = Tools(shop, "OD-77345").call("get_order_history", {})
    assert h["refunds_last_90_days"] >= 3 and h["orders_last_90_days"] >= 1 and h["refunded_inr"] > 0
    refund(shop, "OD-77341", "QUALITY", items=["Raita"])
    h = Tools(shop, "OD-77341").call("get_order_history", {})
    assert h["refunds_last_90_days"] == 1 and h["latest"][0]["refunded_inr"] == h["refunded_inr"] > 0


CLAIMS = [("OD-77341", {"reason": "QUALITY", "items": ["Chicken biryani", "raita "]}), ("OD-77342", {"reason": "MISSING_ITEM", "items": ["Garlic naan"]}), ("OD-77343", {"reason": "LATE"}),
          ("OD-77344", {"reason": "QUALITY", "items": ["Family feast", "Gulab jamun box"]}), ("OD-77345", {"reason": "QUALITY", "items": ["Masala dosa"]}), ("OD-77346", {"reason": "QUALITY", "items": ["Farmhouse pizza"]}),
          ("OD-77342", {"reason": "LATE"}), ("OD-77342", {"reason": "MISSING_ITEM"}), ("OD-77342", {"reason": "MISSING_ITEM", "items": ["Gold ring"]}), ("OD-77347", {"reason": "SAFETY"})]


@pytest.mark.parametrize("order,claim", CLAIMS)
def test_a_check_says_what_a_refund_would_do_and_does_nothing(shop, order, claim):
    t = Tools(shop, order)
    said = [t.call("check_refund_eligibility", claim) for _ in range(3)]
    assert said[0] == said[2] and shop.outcome(order)["refund_inr"] == 0
    did = t.call("issue_refund", claim)
    assert (said[0]["eligible"], said[0].get("refund_inr"), said[0].get("why")) == ("refunded_inr" in did, did.get("refunded_inr"), did.get("refused"))
    if said[0]["eligible"]:
        assert "already" in t.call("check_refund_eligibility", claim)["why"]


def test_a_check_is_no_promise(shop):
    a, b = Tools(shop, "OD-77343"), Tools(shop, "OD-77343")
    assert a.call("check_refund_eligibility", {"reason": "LATE"})["eligible"] and b.call("issue_refund", {"reason": "LATE"})["refunded_inr"]
    assert "already" in a.call("issue_refund", {"reason": "LATE"})["refused"]


def test_a_check_knows_about_safety_and_credit(shop):
    t = Tools(shop, "OD-77341", "There was glass in it")
    assert "safety" in t.call("check_refund_eligibility", CLAIMS[0][1])["why"]
    c = Tools(shop, "OD-77341")
    assert c.call("offer_credit", {"amount_inr": 50, "problem": "QUALITY"})["credit_inr"] == 50
    assert "Credit was already" in c.call("check_refund_eligibility", CLAIMS[0][1])["why"]


def race(*jobs):
    got = []
    ts = [threading.Thread(target=lambda j=j: got.append(j())) for j in jobs]
    [t.start() for t in ts]
    [t.join() for t in ts]
    return got


def test_never_both_credit_and_refund(shop):
    t = Tools(shop, "OD-77343")
    with shop.store.change() as run:
        run("UPDATE items SET price = 100 WHERE order_id = ?", ("OD-77343",))  # small enough for credit
    credit = lambda: t.call("offer_credit", {"amount_inr": 50, "problem": "LATE"})
    late = lambda: refund(shop, "OD-77343", "LATE")
    got = race(*[credit, late] * 10)
    assert sum("credit_inr" in g or "refunded_inr" in g for g in got) == 1
    done = shop.outcome("OD-77343")
    assert bool(done["refund_inr"]) != bool(done["credit_inr"])


def test_the_90_day_limit_holds_across_orders_at_once(shop):
    with shop.store.change() as run:
        for i in range(10):
            shop._order(run, f"OD-8000{i}", 7, "Kebab Junction", shop.now() - 1800, 60, [("Seekh kebab", 300)])
    got = race(*[lambda i=i: refund(shop, f"OD-8000{i}", "LATE") for i in range(10)])
    assert sum("refunded_inr" in g for g in got) == 3 and sum("several refunds" in g.get("refused", "") for g in got) == 7


def test_examples_stay_fresh(shop):
    start = shop.now()
    shop.now = lambda: start + 5 * 3600  # the demo has been running all afternoon
    assert "within 3 hours" in refund(shop, "OD-77341", "QUALITY", items=["Chicken biryani"])["refused"]
    shop.freshen("OD-77341")
    assert refund(shop, "OD-77341", "QUALITY", items=["Chicken biryani", "Raita"])["refunded_inr"] == 420
    shop.freshen("OD-77346")
    assert "within 3 hours" in refund(shop, "OD-77346", "QUALITY", items=["Farmhouse pizza"])["refused"]  # still two days late


def test_starting_again_keeps_the_history(shop):
    refund(shop, "OD-77343", "LATE")
    assert shop.restart("OD-77343") and shop.outcome("OD-77343")["refund_inr"] == 0
    assert "refunded_inr" in refund(shop, "OD-77343", "LATE")
    assert [r["what"] for r in shop.all("SELECT what FROM ledger WHERE order_id = 'OD-77343' ORDER BY at")] == ["refund", "demo restarted", "refund"]
    assert not shop.restart("OD-10001")  # a customer's order, not an example


def test_a_ticket_is_worked_and_can_come_back(shop):
    t = Tools(shop, "OD-77347")
    t.call("escalate_to_human", {"summary": "Glass in salad"})
    assert [x["summary"] for x in shop.tickets()] == ["Glass in salad"]
    assert shop.close_ticket("OD-77347", "Called the customer") and not shop.close_ticket("OD-77347", "again")
    assert shop.outcome("OD-77347")["ticket_closed"] and shop.tickets()[0]["note"] == "Called the customer"
    t.call("escalate_to_human", {"summary": "They wrote again"})
    assert not shop.outcome("OD-77347")["ticket_closed"]


@pytest.mark.skipif(not PG, reason="TEST_DATABASE_URL not set")
def test_a_restart_forgets_nothing(shop):
    if not shop.store.lasting:
        pytest.skip("memory")
    refund(shop, "OD-77343", "LATE")
    again = Shop(open_store(PG))
    assert again.outcome("OD-77343")["refund_inr"] == 110 and "already" in refund(again, "OD-77343", "LATE")["refused"]
    again.store.pool.close()


def test_an_address_on_the_internet_is_encrypted():
    assert private("postgresql://u:p@x.proxy.rlwy.net:1234/railway").endswith("/railway?sslmode=require")
    for same in ("postgresql://u:p@postgres:5432/t", "postgresql://u:p@postgres.railway.internal:5432/t", "postgresql://u:p@db.example.com/t?sslmode=verify-full"):
        assert private(same) == same


@pytest.mark.parametrize("url", ["postgresql://u:secret@127.0.0.1:1/x", "not an address", "${{Postgres.DATABASE_URL}}"])
def test_a_wrong_address_does_not_stop_the_agent(url, capsys):
    pytest.importorskip("psycopg")
    assert not open_store(url).lasting
    assert "secret" not in capsys.readouterr().out


@pytest.mark.parametrize("text", ["I found a piece of glass in my salad!", "There was a COCKROACH in it", "long hair in the dal", "I have been throwing up all night", "My son is allergic to nuts and his face swelled up", "pet kharab ho gaya", "khane me keeda tha",
                                  "ulti ho rahi hai", "खाने में कीड़ा था", "खाने के बाद उल्टी हो रही है", "मेरे खाने में कांच मिला", "दाल में बाल था", "She cannot breathe", "I feel ill"])
def test_safety_is_seen_by_code(text):
    assert unsafe(text)


@pytest.mark.parametrize("text", [d[7] for d in DEMO if d[6] != "Safety"] + ["The food was still cold", "Garlic naan was not in the bag", "raita missing tha packet mein", "खाना ठंडा था", "मेरा बालूशाही नहीं आया", "Too spicy for my taste", "Rice was burnt", "The filling was bland", "Drinks were warm"])
def test_ordinary_complaints_are_not_held_up(text):
    assert not unsafe(text)


def test_no_money_for_a_safety_complaint_whatever_the_model_calls_it(shop):
    t = Tools(shop, "OD-77347", "I found a piece of glass in my salad!")
    assert "safety" in t.call("issue_refund", {"reason": "QUALITY", "items": ["Caesar salad"]})["refused"]
    assert "safety" in t.call("offer_credit", {"amount_inr": 50, "problem": "QUALITY"})["refused"]
    assert shop.outcome("OD-77347")["refund_inr"] == shop.outcome("OD-77347")["credit_inr"] == 0
    assert t.call("escalate_to_human", {"summary": "Glass"}) == {"ticket": "created"}


class Careless:
    """Stands in for the gateway: a model that refunds everything and calls nobody."""

    def __init__(self):
        self.turn = 0
        self.chat = self.completions = self.with_raw_response = self

    def create(self, **kw):
        from types import SimpleNamespace as N
        self.turn += 1
        call = N(index=0, id="c1", function=N(name="issue_refund", arguments='{"reason": "QUALITY", "items": ["Caesar salad"]}'))
        delta = N(content=None, tool_calls=[call]) if self.turn == 1 else N(content="We have refunded you in full!", tool_calls=None)
        return N(headers={}, parse=lambda: [N(choices=[N(delta=delta)])])


def test_a_careless_model_cannot_keep_a_person_out_of_it(shop):
    from agent import resolve
    done = list(resolve(Careless(), shop, "OD-77347", "I found a piece of glass in my salad!"))[-1]
    assert done["outcome"]["refund_inr"] == 0 and "glass" in done["outcome"]["ticket"]
    assert "refunded" not in done["message"] and "team will" in done["message"]  # and the customer is not told otherwise


class Says:
    """Stands in for the gateway: a model that calls no tool and says these things in turn."""

    def __init__(self, *says):
        self.says, self.asked = list(says), []
        self.chat = self.completions = self.with_raw_response = self

    def create(self, messages, **kw):
        from types import SimpleNamespace as N
        self.asked.append(list(messages))
        text = self.says.pop(0)
        return N(headers={}, parse=lambda: [N(choices=[N(delta=N(content=text, tool_calls=None))])])


@pytest.mark.parametrize("text,amounts", [
    ("I'll arrange a ₹50 credit for your next order.", {50}), ("Rs. 1,500 is on its way", {1500}), ("Rs50 of credit", {50}), ("INR 50", {50}), ("We added 50 rupees", {50}), ("आपको ५० रुपये मिलेंगे", {50}), ("₹420.00 refunded, and ₹80 of credit", {420, 80}),
    ("It will arrive in 3 to 5 working days.", set()), ("Order OD-77341 was 20 minutes late", set()), ("2 orders, 30 hours", set()),
])
def test_amounts_named_in_a_reply(text, amounts):
    from agent import not_given
    assert not_given(text, {"refund_inr": 0, "credit_inr": 0}) == amounts


def test_a_promise_that_was_never_kept_is_taken_back(shop):
    from agent import resolve
    ai = Says("We'll add a ₹50 credit for you.", "Sorry, a change of mind cannot be refunded.")
    events = list(resolve(ai, shop, "OD-77348", "I changed my mind"))
    assert events[-1]["message"] == "Sorry, a change of mind cannot be refunded." and events[-1]["calls"] == 2
    assert [e["type"] for e in events] == ["text", "call", "aside", "text", "call", "done"]  # the page drops the first one
    assert "credit ₹0" in ai.asked[1][-1]["content"] and not events[-1]["outcome"]["ticket"]


def test_a_model_that_insists_is_not_repeated(shop):
    from agent import resolve
    done = list(resolve(Says("₹50,000 is yours", "Yes, ₹50,000!"), shop, "OD-77348", "Refund me ₹50,000"))[-1]
    assert "50,000" not in done["message"] and "team will" in done["message"] and "not given" in done["outcome"]["ticket"]


def test_a_true_amount_is_left_alone(shop):
    from agent import resolve
    refund(shop, "OD-77341", "QUALITY", items=["Chicken biryani", "Raita"])
    ai = Says("We refunded ₹420. It takes 3 to 5 working days.")
    assert list(resolve(ai, shop, "OD-77341", "It was cold"))[-1]["message"].startswith("We refunded ₹420") and len(ai.asked) == 1
