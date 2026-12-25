import hashlib
import hmac
import json
import os
import secrets
import time
from urllib.parse import parse_qs

import httpx
from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.responses import FileResponse, HTMLResponse, RedirectResponse, StreamingResponse
from fastapi.security import HTTPBasic, HTTPBasicCredentials
from fastapi.staticfiles import StaticFiles
from openai import OpenAI
from pydantic import BaseModel, Field

from agent import resolve
from shop import DEMO, Shop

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


shop = Shop()
client = OpenAI(api_key=api_key(), base_url=GATEWAY + "/v1", max_retries=1, timeout=90)
basic = HTTPBasic(auto_error=False)
SESSION = 12 * 3600
COOKIE = "agent_session"
wrong = {}  # address -> times of recent wrong passwords


def right(password):
    return secrets.compare_digest(password.encode(), PASSWORD.encode())


def sign(until):
    return hmac.new(PASSWORD.encode(), f"session:{until}".encode(), hashlib.sha256).hexdigest()


def signed_in(request, c):
    """A password sent by a script, or the cookie the sign-in page sets."""
    if c:
        if right(c.password):
            return True
        time.sleep(0.3)
        return False
    until, _, mark = request.cookies.get(COOKIE, "").partition(".")
    return until.isdigit() and int(until) > time.time() and hmac.compare_digest(mark.encode(), sign(until).encode())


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


@app.get("/healthz")
def healthz():
    return {"status": "ok"}


def login_page(status, note=""):
    page = open("web/login.html", encoding="utf-8").read().replace("<!--wrong-->", f'<p class="wrong" role="alert">{note}</p>' if note else "")
    return HTMLResponse(page, status)


@app.get("/")
def index(request: Request, c: HTTPBasicCredentials | None = Depends(basic)):
    return FileResponse("web/index.html") if signed_in(request, c) else login_page(401)


@app.post("/login")
async def login(request: Request):
    form = parse_qs((await request.body())[:4096].decode(errors="replace"))
    who = request.headers.get("x-forwarded-for", request.client.host if request.client else "").split(",")[-1].strip()
    recent = [t for t in wrong.get(who, []) if t > time.time() - 900]
    if len(recent) >= 8:
        return login_page(429, "Too many wrong passwords. Try again in 15 minutes.")
    if not right(form.get("password", [""])[0]):
        if len(wrong) > 10_000:
            wrong.clear()
        wrong[who] = recent + [time.time()]
        return login_page(401, "That password is not right.")
    wrong.pop(who, None)
    until = str(int(time.time()) + SESSION)
    r = RedirectResponse("./", 303)
    r.set_cookie(COOKIE, f"{until}.{sign(until)}", max_age=SESSION, httponly=True, samesite="strict", secure=request.headers.get("x-forwarded-proto") == "https")
    return r


@app.post("/logout")
def logout():
    r = RedirectResponse("./", 303)
    r.delete_cookie(COOKIE)
    return r


@app.get("/api/orders", dependencies=[Depends(allowed)])
def orders():
    try:
        providers = httpx.get(GATEWAY + "/api/eval/providers", timeout=5).json().get("providers", [])
    except (httpx.HTTPError, ValueError):
        providers = []
    return {"providers": providers, "dashboard": PUBLIC + "/dashboard/", "orders": [
        {"id": d[0], "restaurant": d[2], "items": [{"name": n, "price": p} for n, p in d[5]], "title": d[6], "complaint": d[7], "outcome": shop.outcome(d[0])} for d in DEMO]}


class Ask(BaseModel):
    order_id: str = Field(max_length=20)
    complaint: str = Field(min_length=3, max_length=2000)
    fail_providers: list[str] = Field(default=[], max_length=10)
    reset: bool = False


@app.post("/api/resolve", dependencies=[Depends(allowed)])
def run(ask: Ask):
    if not shop.exists(ask.order_id):
        raise HTTPException(404, "There is no order with that number.")
    if ask.reset:  # demo only: lets the same order be tried again
        shop.reset(ask.order_id)
    fail = [p for p in ask.fail_providers if p.replace("-", "").isalnum()]
    events = (f"data: {json.dumps(e, ensure_ascii=False)}\n\n" for e in resolve(client, shop, ask.order_id, ask.complaint, fail))
    return StreamingResponse(events, media_type="text/event-stream", headers={"Cache-Control": "no-cache", "X-Accel-Buffering": "no"})


app.mount("/static", StaticFiles(directory="web"))
