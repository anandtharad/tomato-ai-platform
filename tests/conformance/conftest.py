import json
import os
import urllib.error
import urllib.request

import pytest
from openai import OpenAI

BASE = os.environ.get("BASE_URL", "http://localhost:8080").rstrip("/")


def http(method, path, body=None, headers=None, base=BASE):
    data = body if isinstance(body, bytes) else json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + path, data, {"Content-Type": "application/json", **(headers or {})}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            return r.status, dict(r.headers), r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, dict(e.headers), e.read().decode()


def new_team(**kw):
    kw.setdefault("cache", False)  # most tests are about what a provider does
    status, _, text = http("POST", "/api/eval/team", kw)
    assert status == 200, text
    return json.loads(text)["api_key"]


def client(key, **kw):
    return OpenAI(api_key=key, base_url=BASE + "/v1", max_retries=0, timeout=60, **kw)


def providers():
    return json.loads(http("GET", "/api/eval/providers")[2])["providers"]


def only(name):
    """Chaos header that leaves a single provider standing."""
    return {"X-Tomato-Chaos": "fail-provider=" + ",".join(p for p in providers() if p != name)}


@pytest.fixture(scope="session")
def ai():
    return client(new_team(rpm=5000))
