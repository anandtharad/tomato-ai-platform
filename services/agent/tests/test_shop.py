import threading

import pytest

from shop import DEMO, Shop, Tools


@pytest.fixture
def shop():
    return Shop()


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
    for bad in (0, 101, 50000, "100", True):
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
