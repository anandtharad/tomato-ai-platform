# Tomato AI Platform

One OpenAI-compatible endpoint in front of six LLM providers, with routing, fallback, circuit breaking, rate limits and ₹ budgets per team.

**Status: the gateway works, checked live against Groq, Gemini and OpenRouter, and in simulation against all six providers.** See [What is not built](#what-is-not-built).

## Run it

```bash
make env          # writes infra/.env with fresh secrets
make mock         # no API keys needed: every provider is simulated
curl -XPOST localhost/api/eval/team -d '{"rpm":60,"budget_inr":100}'
```

Then point any OpenAI SDK at `http://localhost/v1` with the returned key and `model="auto"`.

For real providers, add at least two keys to `infra/.env` and run `make up`. Set `SITE_ADDRESS` to a hostname that resolves to the machine and Caddy obtains a certificate. To host it on Railway instead, see [docs/DEPLOY.md](docs/DEPLOY.md).

## What happens to a request

1. **Authenticate** against an in-memory snapshot of teams and keys. Postgres can be down.
2. **Guard**: phone numbers, emails, Aadhaar, PAN, UPI, cards, GSTINs and OTPs become placeholders such as `[PHONE_1]`, in any Indian script's digits. Providers, traces and logs only ever see the placeholders. Then blocked topics: a keyword match on user messages, 403 if it hits.
3. **Admit**: one atomic Redis script checks requests per minute, holds the estimated cost against the team budget, and checks the daily platform cap.
4. **Plan**: models that support the request, ordered by the team's policy (`cheapest`, `fastest` by measured time to first token, `best`), alternating providers. Free backup providers always come last.
5. **Call**: always streamed upstream, so a hung provider is noticed at the first token (4 s while other models are untried, 8 s on the last round). Nothing is sent to the caller until real content arrives, so any earlier failure falls back.
6. **Check JSON**: if the caller gave a `response_format`, the reply is validated, with one repair attempt and then a 422.
7. **Reply**, then settle the exact cost and queue a trace after the response is finished.

A separate service, `console`, moves traces from the Redis queue into Postgres and serves the dashboard. If it is down, requests are unaffected and up to about 20,000 traces wait for it; beyond that, or if Redis is down, traces are dropped and the dashboard shows how many a gateway dropped.

| Situation | Behaviour |
|---|---|
| 429, 5xx, timeout, network, bad key at a provider | next provider |
| Every model failed | two retries with jittered backoff, then 502 |
| Provider dies mid-answer, non-streaming | falls back; the caller never notices |
| Provider dies mid-answer, streaming | error event; half an answer cannot be taken back |
| 400 from a provider | one more provider is tried, then the 400 is returned |
| Postgres down | traffic continues; new teams cannot be created |
| Redis down | 503: spending cannot be checked, so nothing is sent |

**Circuit breaker**, one per model: opens at 50% failures over 20 requests in 10 s, or 5 failures in a row. Rests 5 s, doubling to 60 s. Then up to 3 live requests probe it and 2 successes close it. If every model is resting, requests are sent anyway.

**Chaos**: `X-Tomato-Chaos: fail-provider=a,b` fails those providers for that request. No provider call is made and the breaker does not count it, so tests cannot reroute other teams.

## API

| | |
|---|---|
| `POST /v1/chat/completions` | OpenAI format, plus optional `"tomato": {"policy": "best", "restore_pii": true, "conversation_id": "…"}` |
| `GET /v1/models`, `GET /v1/usage` | models; this team's spend |
| `POST /api/eval/team`, `GET /api/eval/providers` | grader hooks, only with `EVAL_HOOKS_ENABLED=true` |
| `/dashboard/` | response times, spend by team, model health, and every request; password in `CONSOLE_PASSWORD` |
| `:9090/metrics` | Prometheus, private network only |

Replies contain placeholders unless `restore_pii` is set. Set `"pii": "strict"` in `tomato`, or on a team, to also hide names, addresses, dates of birth, bank accounts and passwords in English, Hinglish and Indian languages. It uses the [Kavach](https://huggingface.co/unintellect/kavach-v1) model in `services/guard`. It hides every name, public figures included, so it is off by default; if the model is unreachable, strict requests are refused rather than sent. Personal data inside images is not detected. A streamed request with a JSON `response_format` arrives in one piece, because JSON cannot be repaired once sent.

`logprobs` is rejected. `temperature` and `top_p` are dropped for models that refuse them, and `seed` where unsupported.

## Prompts and evals

Prompts live in a registry, not in application code. A version never changes once saved; `production` points at one of them.

```json
{"model": "auto", "messages": [], "tomato": {"prompt": {"slug": "refund_triage",
  "variables": {"complaint": "Biryani was cold", "minutes_late": 10, "hours_since_delivery": 1}}}}
```

Missing, extra or wrongly typed variables are a 400. The version used is in the `X-Tomato-Prompt` header and on the trace.

Evals run the same cases through several versions and models, with fallback off, and report accuracy, latency, cost and cost per right answer. Going live needs a run where the new version is better with at least 95% confidence (10,000 bootstrap resamples over cases), or no worse and cheaper; otherwise a person must give a reason, which is kept. A change reaches every gateway in under a second, with no deploy.

An example ships with the platform. On 2026-12-25, 20 cases on real models:

| Version | Model | Accuracy | p50 | p95 | ₹ per 1,000 calls |
|---|---|---|---|---|---|
| 1 | openai/gpt-oss-120b | 60% | 400 ms | 549 ms | 11.67 |
| 1 | gemini-3.5-flash-lite | 65% | 684 ms | 2,911 ms | 6.64 |
| 2, spells out the policy | openai/gpt-oss-120b | 100% | 398 ms | 573 ms | 14.37 |
| 2, spells out the policy | gemini-3.5-flash-lite | 95% | 666 ms | 1,188 ms | 10.80 |

The cases were written alongside the policy in version 2, so this shows the tooling works, not how well either prompt handles real complaints.

## The reference app: a refund agent

`services/agent` resolves complaints about food orders, at `/agent/`. It uses the ordinary OpenAI SDK pointed at the gateway: no provider SDK, no provider key.

**The model never decides an amount.** It picks a tool and a reason; code works out the refund from the order and enforces the rules. Tools are tied to one order, refunds over ₹500 or for customers with frequent refunds go to a person, and one order can only be refunded once. A complaint that says "refund ₹50,000" has nothing to act on.

What the page reports comes from the database, not from what the model claims. If the gateway refuses, every provider fails or the model stalls, the customer still gets an answer and a person gets the case.

Its prompt is `refund_agent` in the registry. All the calls of one run share a conversation, so the dashboard shows the run as a whole. The orders are invented and live in memory: a restart resets them.

## Tests

```bash
make test lint                                                                    # TEST_REDIS_URL enables the budget tests
BASE_URL=http://localhost python -m pytest -n 4 tests/conformance/test_contract.py   # any deployment, uses the official SDK
BASE_URL=http://localhost MOCK_URL=http://localhost:18090 python -m pytest tests/conformance/test_faults.py tests/conformance/test_guardrails.py
BASE_URL=http://localhost MOCK_URL=http://localhost:18090 CONSOLE_PASSWORD=... python -m pytest tests/conformance/test_traces.py tests/conformance/test_registry.py tests/conformance/test_agent.py
```

The simulator enforces the providers' documented quirks, so a request the real API would refuse fails here too, as far as the documentation goes.

**Preliminary overhead**, simulated provider, 50 concurrent streams for 20 s, everything including the load generator on one 4-vCPU container: p50 2.7 ms, p95 4.9 ms, p99 6.7 ms up to the first token, 5,457 requests, no errors. Pattern redaction adds about 0.3 ms per 1,000 characters. Strict mode added 22 to 29 ms at p95 with up to 19 new 170-character messages a second on 2 threads, and 62 ms with 50 users at 24 a second; repeated text is cached. The semantic cache will add more.

## What is not built

Semantic cache, an LLM judge for open-ended answers, screens for managing teams, keys and budgets.

Prices and model settings are in [`catalog.json`](services/gateway/internal/provider/catalog.json), read from the providers' pricing pages on 2026-12-25. Its quality scores are starting guesses until evals replace them. Departures from the original design are in [docs/CHANGES.md](docs/CHANGES.md).
