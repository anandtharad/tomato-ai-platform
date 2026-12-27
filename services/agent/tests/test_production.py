"""With AGENT_MODE=production no refund is ever kept where a restart forgets it."""
import json
import os
import socket
import subprocess
import sys
import threading
import time
from urllib.parse import urlsplit

import pytest

from agent import UNKNOWN, resolve
from shop import DEMO, Shop, Tools
from store import Unavailable, open_store
from test_shop import Careless

PG = os.environ.get("TEST_DATABASE_URL")
postgres = pytest.mark.skipif(not PG, reason="TEST_DATABASE_URL not set")


@pytest.mark.parametrize("url", [None, "", "postgresql://u:secret@127.0.0.1:1/x", "not an address"])
def test_it_does_not_start_without_its_database(url):
    pytest.importorskip("psycopg")
    with pytest.raises(SystemExit) as e:
        open_store(url, "production")
    assert "production" in str(e.value) and "secret" not in str(e.value)


def test_a_mode_nobody_knows_is_refused():
    with pytest.raises(SystemExit):
        open_store(None, "prod")  # a slip here must not mean a demo


@pytest.mark.parametrize("env,starts", [({}, True), ({"AGENT_MODE": "production"}, False), ({"AGENT_MODE": "Production "}, False), ({"AGENT_MODE": "live"}, False)])
def test_the_app_itself(env, starts):
    p = subprocess.run([sys.executable, "-c", "import app; print(app.MODE, app.shop.store.lasting, app.RESTARTS)"], capture_output=True, text=True, timeout=60,
                       cwd=os.path.join(os.path.dirname(__file__), ".."), env={"PATH": os.environ["PATH"], "GATEWAY_URL": "http://127.0.0.1:1", "TOMATO_API_KEY": "x", "AGENT_PASSWORD": "long-enough-password", **env})
    assert (p.returncode == 0) is starts, p.stderr[-500:]
    if starts:
        assert p.stdout.split() == ["demo", "False", "True"]


class Line:
    """A connection to Postgres that can be cut."""

    def __init__(self, url):
        u = urlsplit(url)
        self.to, self.cut, self.open = (u.hostname, u.port), False, []
        self.server = socket.create_server(("127.0.0.1", 0))
        self.url = url.replace(f"{u.hostname}:{u.port}", f"127.0.0.1:{self.server.getsockname()[1]}")
        threading.Thread(target=self.accept, daemon=True).start()

    def accept(self):
        while True:
            down, _ = self.server.accept()
            if self.cut:
                down.close()
                continue
            up = socket.create_connection(self.to)
            self.open += [down, up]
            for a, b in ((down, up), (up, down)):
                threading.Thread(target=self.copy, args=(a, b), daemon=True).start()

    def copy(self, a, b):
        try:
            while data := a.recv(65536):
                b.sendall(data)
        except OSError:
            pass
        self.shut(a, b)

    def shut(self, *all):
        for s in all:
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

    def down(self):
        self.cut = True
        self.shut(*self.open)
        self.open = []


@pytest.fixture
def world():
    import psycopg
    with psycopg.connect(PG, autocommit=True) as c:
        c.execute("DROP SCHEMA IF EXISTS refund_agent CASCADE")
    line = Line(PG)
    shop = Shop(open_store(line.url, "production"))
    yield line, shop
    shop.store.pool.close()


@postgres
def test_it_starts_without_made_up_orders():
    import psycopg
    with psycopg.connect(PG, autocommit=True) as c:
        c.execute("DROP SCHEMA IF EXISTS refund_agent CASCADE")
    shop = Shop(open_store(PG, "production"), examples=False)
    assert shop.store.lasting and shop.one("SELECT count(*) AS n FROM orders")["n"] == 0 and not shop.exists(DEMO[0][0])
    shop.store.pool.close()


@postgres
def test_a_lost_database_refuses_and_forgets_nothing(world):
    line, shop = world
    assert shop.store.alive() and "refunded_inr" in Tools(shop, "OD-77343").call("issue_refund", {"reason": "LATE"})
    line.down()
    assert not shop.store.alive()
    with pytest.raises(Unavailable):
        Tools(shop, "OD-77342").call("issue_refund", {"reason": "MISSING_ITEM", "items": ["Garlic naan"]})
    line.cut = False
    assert shop.outcome("OD-77343")["refund_inr"] == 110 and shop.outcome("OD-77342")["refund_inr"] == 0
    assert Tools(shop, "OD-77342").call("issue_refund", {"reason": "MISSING_ITEM", "items": ["Garlic naan"]})["refunded_inr"] == 60


@postgres
def test_it_is_back_as_soon_as_its_database_is(world):
    line, shop = world
    line.down()
    end = time.time() + 16  # long enough for a patient pool to have stopped looking often
    while time.time() < end:
        assert not shop.store.alive()
    line.cut = False
    back = time.time()
    assert shop.store.alive(), "the first request after an outage was refused"
    assert time.time() - back < 5


@postgres
@pytest.mark.parametrize("after", [1, 2])
def test_the_customer_is_not_promised_anything(world, after):
    """The database goes before the refund, or just after it. The model goes on to say that
    all is well, and the customer must not hear it."""
    line, shop = world

    class Cut(Careless):
        def create(self, **kw):
            if self.turn == after - 1:
                line.down()
            return super().create(**kw)

    events = list(resolve(Cut(), shop, "OD-77347", "The salad was warm"))
    done = events[-1]
    assert done["type"] == "done" and done["message"] == UNKNOWN and done["outcome"] is None and json.dumps(done)
    line.cut = False
    paid = shop.outcome("OD-77347")["refund_inr"]
    assert paid == (0 if after == 1 else 280)  # and asking again tells the truth
    again = Tools(shop, "OD-77347").call("issue_refund", {"reason": "QUALITY", "items": ["Caesar salad"]})
    assert "already" in again["refused"] if after == 2 else again["refunded_inr"] == 280
