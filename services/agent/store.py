"""Where the agent keeps its records: Postgres when DATABASE_URL is set, otherwise
memory, which a restart empties. Both take the same SQL."""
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


class Memory:
    lasting = False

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
        # A schema of its own, so the platform's tables can share the database.
        psycopg.connect(url, connect_timeout=10).close()  # says at once if the address is wrong
        self.pool = psycopg_pool.ConnectionPool(url, min_size=1, max_size=4, check=psycopg_pool.ConnectionPool.check_connection,
                                                kwargs={"row_factory": psycopg.rows.dict_row, "options": "-c search_path=refund_agent"})
        with self.pool.connection() as c:
            c.execute("SELECT pg_advisory_xact_lock(77341)")
            c.execute("CREATE SCHEMA IF NOT EXISTS refund_agent")
            c.execute(SCHEMA)

    @contextlib.contextmanager
    def change(self, about=""):
        """Everything inside happens at once or not at all. Changes about the same
        customer wait for each other, on every copy of the agent."""
        with self.pool.connection() as c:
            c.execute("SELECT pg_advisory_xact_lock(77342, %s)", (zlib.crc32(about.encode()) - 2**31,))
            yield lambda q, a=(): c.execute(q.replace("?", "%s"), a)

    def all(self, q, *a):
        with self.pool.connection() as c:
            return c.execute(q.replace("?", "%s"), a).fetchall()


def private(url):
    """An address on the open internet must be encrypted, unless it says otherwise."""
    host = urlsplit(url).hostname or ""
    if "sslmode=" in url or "." not in host or host.endswith(".internal") or host == "127.0.0.1":
        return url
    return url + ("&" if "?" in url else "?") + "sslmode=require"


def open_store(url):
    """A database that cannot be reached must not take the agent down: it starts with
    records in memory instead, and its page says so."""
    if not url:
        return Memory()
    try:
        return Postgres(private(url.strip()))
    except Exception as e:  # the message could hold the address, so only its kind is shown
        print(f"DATABASE_URL cannot be used ({type(e).__name__}); records are kept in memory until the next restart", flush=True)
        return Memory()
