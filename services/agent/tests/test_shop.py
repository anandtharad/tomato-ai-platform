import os
import threading

import pytest

from shop import DEMO, Shop, Tools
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
    assert t.call("get_order", {})["total_inr"] == t.call("get_order", {"order_id": "OD-77341"})["total_inr"] == 420
    assert "refused" in t.call("get_order", {"order_id": "OD-77344"})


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
