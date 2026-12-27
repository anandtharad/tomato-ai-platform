"""Where the agent keeps its records: Postgres when DATABASE_URL is set, otherwise
memory, which a restart empties. Both take the same SQL. Memory is for a demo: with
AGENT_MODE=production there is Postgres or there is no agent."""
import contextlib
import sqlite3
import threading
import zlib
from urllib.parse import urlsplit

SCHEMA = """
CREATE TABLE IF NOT EXISTS customers (id TEXT PRIMARY KEY, name TEXT NOT NULL, phone TEXT NOT NULL, email TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS orders (id TEXT PRIMARY KEY, customer TEXT NOT NULL REFERENCES customers, restaurant TEXT NOT NULL, delivered DOUBLE PRECISION NOT NULL, late INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS items (order_id TEXT NOT NULL REFERENCES orders, name TEXT NOT NULL, price INTEGER NOT NULL CHECK (price > 0));
CREATE TABLE IF NOT EXISTS refunds (order_id TEXT PRIMARY KEY REFERENCES orders, customer TEXT NOT NULL, amount INTEGER NOT NULL CHECK (amount > 0), reason TEXT NOT NULL, at DOUBLE PRECISION NOT NULL);
CREATE TABLE IF NOT EXISTS credits (order_id TEXT PRIMARY KEY REFERENCES orders, amount INTEGER NOT NULL CHECK (amount > 0), at DOUBLE PRECISION NOT NULL);
CREATE TABLE IF NOT EXISTS tickets (order_id TEXT PRIMARY KEY REFERENCES orders, summary TEXT NOT NULL, at DOUBLE PRECISION NOT NULL, told INTEGER NOT NULL DEFAULT 0, closed DOUBLE PRECISION, note TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS items_order ON items (order_id);
CREATE INDEX IF NOT EXISTS refunds_customer ON refunds (customer, at);
CREATE TABLE IF NOT EXISTS ledger (at DOUBLE PRECISION NOT NULL, order_id TEXT NOT NULL, what TEXT NOT NULL, amount INTEGER NOT NULL, detail TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, until DOUBLE PRECISION NOT NULL);
CREATE TABLE IF NOT EXISTS wrong_passwords (who TEXT NOT NULL, at DOUBLE PRECISION NOT NULL);
"""


class Unavailable(Exception):
    """The records cannot be reached. Nothing may be promised until they can: a change may
    even have been stored, with only the answer lost."""


class Memory:
    lasting = False

    def alive(self):
        return True

    def __init__(self, path=":memory:"):
        self.db = sqlite3.connect(path, check_same_thread=False, isolation_level=None)
        self.db.row_factory = sqlite3.Row
        self.lock = threading.RLock()
        self.db.executescript(SCHEMA)

    @contextlib.contextmanager
    def change(self, about=""):
        """Everything inside happens at once or not at all, one change at a time."""
        with self.lock:
            self.db.execute("BEGIN IMMEDIATE")
            try:
                yield self.db.execute
                self.db.execute("COMMIT")
            except BaseException:
                self.db.execute("ROLLBACK")
                raise

    def all(self, q, *a):
        with self.lock:
            return self.db.execute(q, a).fetchall()


class Postgres:
    lasting = True

    def __init__(self, url):
        import psycopg
        import psycopg.rows
        import psycopg_pool
        self.gone = (psycopg.OperationalError, psycopg.InterfaceError, psycopg_pool.PoolTimeout, psycopg_pool.PoolClosed)
        # A schema of its own, so the platform's tables can share the database.
        psycopg.connect(url, connect_timeout=10).close()  # says at once if the address is wrong
        # Left alone, the pool waits longer after each failed attempt, for minutes in the end,
        # and refuses everybody although the database is back. Given up after 3 seconds, it
        # tries afresh with the next request.
        self.pool = psycopg_pool.ConnectionPool(url, min_size=1, max_size=4, timeout=5, reconnect_timeout=3, check=psycopg_pool.ConnectionPool.check_connection,
                                                kwargs={"row_factory": psycopg.rows.dict_row, "options": "-c search_path=refund_agent"})
        with self.pool.connection() as c:
            c.execute("SELECT pg_advisory_xact_lock(77341)")
            c.execute("CREATE SCHEMA IF NOT EXISTS refund_agent")
            c.execute(SCHEMA)

    @contextlib.contextmanager
    def reach(self):
        try:
            with self.pool.connection() as c:
                yield c
        except self.gone as e:  # its message could hold the address
            raise Unavailable(type(e).__name__) from None

    def alive(self):
        try:
            return bool(self.all("SELECT 1 AS x"))
        except Unavailable:
            return False

    @contextlib.contextmanager
    def change(self, about=""):
        """Everything inside happens at once or not at all. Changes about the same
        customer wait for each other, on every copy of the agent."""
        with self.reach() as c:
            c.execute("SELECT pg_advisory_xact_lock(77342, %s)", (zlib.crc32(about.encode()) - 2**31,))
            yield lambda q, a=(): c.execute(q.replace("?", "%s"), a)

    def all(self, q, *a):
        with self.reach() as c:
            return c.execute(q.replace("?", "%s"), a).fetchall()


def private(url):
    """An address on the open internet must be encrypted, unless it says otherwise."""
    host = urlsplit(url).hostname or ""
    if "sslmode=" in url or "." not in host or host.endswith(".internal") or host == "127.0.0.1":
        return url
    return url + ("&" if "?" in url else "?") + "sslmode=require"


MODES = ("demo", "production")


def open_store(url, mode="demo"):
    """In a demo, a database that cannot be reached must not take the agent down: it starts
    with records in memory instead, and its page says so. In production it must: a refund
    that a restart forgets is worse than no agent."""
    if mode not in MODES:
        raise SystemExit(f"AGENT_MODE must be one of: {', '.join(MODES)}")
    if not url:
        if mode == "production":
            raise SystemExit("AGENT_MODE=production needs DATABASE_URL: refunds are not kept in memory")
        return Memory()
    try:
        return Postgres(private(url.strip()))
    except Exception as e:  # the message could hold the address, so only its kind is shown
        if mode == "production":
            raise SystemExit(f"DATABASE_URL cannot be used ({type(e).__name__}), and AGENT_MODE=production does not start without it") from None
        print(f"DATABASE_URL cannot be used ({type(e).__name__}); records are kept in memory until the next restart", flush=True)
        return Memory()
