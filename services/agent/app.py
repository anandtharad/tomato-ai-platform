import hashlib
import hmac
import json
import os
import secrets
import threading
import time
from urllib.parse import parse_qs

import httpx
from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.responses import FileResponse, HTMLResponse, JSONResponse, RedirectResponse, StreamingResponse
from fastapi.security import HTTPBasic, HTTPBasicCredentials
from fastapi.staticfiles import StaticFiles
from openai import OpenAI
from pydantic import BaseModel, Field

from agent import resolve
from shop import DEMO, Shop
from store import Unavailable, open_store

GATEWAY = os.environ["GATEWAY_URL"].rstrip("/")
PUBLIC = os.environ.get("GATEWAY_PUBLIC_URL", GATEWAY).rstrip("/")
PASSWORD = os.environ.get("AGENT_PASSWORD", "")
if len(PASSWORD) < 12:
    raise SystemExit("AGENT_PASSWORD must be at least 12 characters: each run spends real model quota")


def api_key():
    """Use the team key given, or create a team of our own if the gateway allows it."""
    if key := os.environ.get("TOMATO_API_KEY"):
        return key
    for _ in range(30):
        try:
            r = httpx.post(GATEWAY + "/api/eval/team", json={"name": "refund-agent", "rpm": 120, "budget_inr": 50, "blocked_topics": ["medical advice", "legal advice"]}, timeout=5)
            r.raise_for_status()
            return r.json()["api_key"]
        except httpx.HTTPError as e:
            print("waiting for the gateway:", type(e).__name__, flush=True)
            time.sleep(2)
    raise SystemExit("Set TOMATO_API_KEY, or turn on EVAL_HOOKS_ENABLED at the gateway")


# demo: made-up orders, which may be kept in memory. production: real ones, which may not.
MODE = os.environ.get("AGENT_MODE", "demo").strip().lower()
DEMOING = MODE != "production"
shop = Shop(open_store(os.environ.get("DATABASE_URL"), MODE), examples=DEMOING)
RESTARTS = DEMOING and os.environ.get("DEMO_RESTARTS", "on") == "on"  # off where the orders are real
client = OpenAI(api_key=api_key(), base_url=GATEWAY + "/v1", max_retries=1, timeout=90)
basic = HTTPBasic(auto_error=False)
SESSION = 12 * 3600
COOKIE = "agent_session"


GUEST = os.environ.get("DEMO_PASSWORD", "") if DEMOING else ""  # a second password, for judges


def right(password):
    return any(p and secrets.compare_digest(password.encode(), p.encode()) for p in (PASSWORD, GUEST))


def session_id(token):
    """Only this is stored. It depends on the password too, so a new password signs
    everybody out."""
    return hmac.new(PASSWORD.encode(), token.encode(), hashlib.sha256).hexdigest()


def signed_in(request, c):
    """A password sent by a script, or the cookie the sign-in page sets."""
    if c:
        if right(c.password):
            return True
        time.sleep(0.3)
        return False
    token = request.cookies.get(COOKIE, "")
    return bool(token) and shop.one("SELECT 1 AS x FROM sessions WHERE id = ? AND until > ?", session_id(token), time.time()) is not None


def allowed(request: Request, c: HTTPBasicCredentials | None = Depends(basic)):
    if not signed_in(request, c):
        raise HTTPException(401, "Password required")


app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)


@app.middleware("http")
async def headers(request: Request, call_next):
    if request.method != "GET" and request.headers.get("sec-fetch-site", "same-origin") not in ("same-origin", "none"):
        return StreamingResponse(iter(()), 403)
    r = await call_next(request)
    r.headers["Content-Security-Policy"] = "default-src 'self'; frame-ancestors 'none'; form-action 'self'"
    r.headers["X-Content-Type-Options"] = "nosniff"
    return r


@app.exception_handler(Unavailable)
def unavailable(request: Request, e: Unavailable):
    return JSONResponse({"detail": "The records cannot be reached. Nothing was changed that we can confirm; try again in a few minutes."}, 503, {"Retry-After": "30"})


@app.get("/healthz")
def healthz():
    if not DEMOING and not shop.store.alive():
        raise Unavailable("health check")
    return {"status": "ok", "mode": MODE}


def login_page(status, note=""):
    page = open("web/login.html", encoding="utf-8").read().replace("<!--wrong-->", f'<p class="wrong" role="alert">{note}</p>' if note else "")
    return HTMLResponse(page, status)


@app.get("/")
def index(request: Request, c: HTTPBasicCredentials | None = Depends(basic)):
    return FileResponse("web/index.html") if signed_in(request, c) else login_page(401)


@app.get("/login")
def login_address():
    return RedirectResponse("./", 303)  # opened or reloaded by hand; the sign-in page is the front page


@app.post("/login")
async def login(request: Request):
    form = parse_qs((await request.body())[:4096].decode(errors="replace"))
    who = request.headers.get("x-forwarded-for", request.client.host if request.client else "").split(",")[-1].strip()
    since = time.time() - 900
    if shop.one("SELECT count(*) AS n FROM wrong_passwords WHERE who = ? AND at > ?", who, since)["n"] >= 8:
        return login_page(429, "Too many wrong passwords. Try again in 15 minutes.")
    if not right(form.get("password", [""])[0]):
        with shop.store.change(who) as run:
            run("DELETE FROM wrong_passwords WHERE at < ?", (since,))
            run("INSERT INTO wrong_passwords VALUES (?,?)", (who, time.time()))
        return login_page(401, "That password is not right.")
    token = secrets.token_urlsafe(32)
    with shop.store.change(who) as run:
        run("DELETE FROM wrong_passwords WHERE who = ?", (who,))
        run("DELETE FROM sessions WHERE until < ?", (time.time(),))
        run("INSERT INTO sessions VALUES (?,?)", (session_id(token), time.time() + SESSION))
    r = RedirectResponse("./", 303)
    r.set_cookie(COOKIE, token, max_age=SESSION, httponly=True, samesite="strict", secure=request.headers.get("x-forwarded-proto") == "https")
    return r


@app.post("/logout")
def logout(request: Request):
    with shop.store.change() as run:
        run("DELETE FROM sessions WHERE id = ?", (session_id(request.cookies.get(COOKIE, "")),))
    r = RedirectResponse("./", 303)
    r.delete_cookie(COOKIE)
    return r


@app.get("/api/orders", dependencies=[Depends(allowed)])
def orders():
    try:
        providers = httpx.get(GATEWAY + "/api/eval/providers", timeout=5).json().get("providers", [])
    except (httpx.HTTPError, ValueError):
        providers = []
    return {"providers": providers, "dashboard": PUBLIC + "/dashboard/", "restarts": RESTARTS, "lasting": shop.store.lasting, "tickets": shop.tickets(), "orders": [
        {"id": d[0], "restaurant": d[2], "items": [{"name": n, "price": p} for n, p in d[5]], "title": d[6], "complaint": d[7], "outcome": shop.outcome(d[0])} for d in DEMO if shop.exists(d[0])]}


class Ask(BaseModel):
    order_id: str = Field(max_length=20)
    complaint: str = Field(min_length=3, max_length=2000)
    fail_providers: list[str] = Field(default=[], max_length=10)


@app.post("/api/resolve", dependencies=[Depends(allowed)])
def run(ask: Ask):
    if not shop.exists(ask.order_id):
        raise HTTPException(404, "There is no order with that number.")
    fail = [p for p in ask.fail_providers if p.replace("-", "").isalnum()]
    events = (f"data: {json.dumps(e, ensure_ascii=False)}\n\n" for e in resolve(client, shop, ask.order_id, ask.complaint, fail))
    return StreamingResponse(events, media_type="text/event-stream", headers={"Cache-Control": "no-cache", "X-Accel-Buffering": "no"})


@app.post("/api/orders/{order_id}/restart", dependencies=[Depends(allowed)])
def restart(order_id: str):
    if not RESTARTS:
        raise HTTPException(403, "Orders cannot be started again here.")
    if not shop.restart(order_id):
        raise HTTPException(404, "Only the example orders can be started again.")
    return shop.outcome(order_id)


class Close(BaseModel):
    note: str = Field(min_length=3, max_length=500)


@app.post("/api/tickets/{order_id}/close", dependencies=[Depends(allowed)])
def close(order_id: str, c: Close):
    if not shop.close_ticket(order_id, c.note):
        raise HTTPException(404, "There is no open ticket for that order.")
    return {"ok": True}


def tell():
    """Sends each new ticket to TICKET_WEBHOOK, and keeps trying until it is taken."""
    while True:
        time.sleep(5)
        try:
            for t in shop.all("SELECT order_id, summary, at FROM tickets WHERE told = 0 AND closed IS NULL ORDER BY at LIMIT 20"):
                httpx.post(WEBHOOK, json={"text": f"Refund agent needs a person for order {t['order_id']}: {t['summary']}"}, timeout=5).raise_for_status()
                with shop.store.change(t["order_id"]) as run:
                    run("UPDATE tickets SET told = 1 WHERE order_id = ? AND at = ?", (t["order_id"], t["at"]))
        except Exception as e:  # whatever it is, the next round tries again
            print("ticket not sent yet:", type(e).__name__, flush=True)


if WEBHOOK := os.environ.get("TICKET_WEBHOOK"):
    threading.Thread(target=tell, daemon=True).start()

app.mount("/static", StaticFiles(directory="web"))
