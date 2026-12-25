import json
import os
import secrets
import time

import httpx
from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.responses import FileResponse, StreamingResponse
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
basic = HTTPBasic()


def allowed(c: HTTPBasicCredentials = Depends(basic)):
    if not secrets.compare_digest(c.password.encode(), PASSWORD.encode()):
        time.sleep(0.3)
        raise HTTPException(401, "Password required", {"WWW-Authenticate": 'Basic realm="Refund agent"'})


app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)


@app.middleware("http")
async def headers(request: Request, call_next):
    if request.method != "GET" and request.headers.get("sec-fetch-site", "same-origin") not in ("same-origin", "none"):
        return StreamingResponse(iter(()), 403)
    r = await call_next(request)
    r.headers["Content-Security-Policy"] = "default-src 'self'; frame-ancestors 'none'"
    r.headers["X-Content-Type-Options"] = "nosniff"
    return r


@app.get("/healthz")
def healthz():
    return {"status": "ok"}


@app.get("/", dependencies=[Depends(allowed)])
def index():
    return FileResponse("web/index.html")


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
