"""Identical requests at the same moment share one provider call. Counts calls at
mockllm, so nothing else may be using it: run this on its own, not in parallel."""
import json
import os
import uuid
from concurrent.futures import ThreadPoolExecutor

import pytest

from conftest import client, http, new_team
from test_cache import ask

MOCK = os.environ.get("MOCK_URL")
pytestmark = pytest.mark.skipif(not MOCK, reason="needs mockllm")


@pytest.fixture
def ai():
    return client(new_team(rpm=5000, cache=True))


def calls():
    return sum(json.loads(http("GET", "/_state", base=MOCK)[2])["hits"].values())


@pytest.mark.parametrize("stream", [False, True])
def test_a_burst_of_the_same_question_is_one_call(ai, stream):
    text = f"Take your time: what is on the menu today, {uuid.uuid4()}?"

    def one(_):
        r = ai.chat.completions.with_raw_response.create(model="auto", messages=[{"role": "user", "content": text}], stream=stream)
        body = r.parse()
        words = "".join(c.choices[0].delta.content or "" for c in body if c.choices) if stream else body.choices[0].message.content
        return r.headers["x-tomato-cache"], words
    before = calls()
    with ThreadPoolExecutor(40) as pool:
        got = list(pool.map(one, range(40)))
    assert calls() - before <= 2  # one per gateway
    kinds = [k for k, _ in got]
    assert len({w for _, w in got}) == 1 and got[0][1] and kinds.count("miss") <= 2 and "hit-shared" in kinds


def test_different_questions_are_not_shared(ai):
    before = calls()
    with ThreadPoolExecutor(10) as pool:
        list(pool.map(lambda i: ask(ai, f"What is dish number {i} of {uuid.uuid4()}?"), range(10)))
    assert calls() - before == 10
