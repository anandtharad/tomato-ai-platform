# Tomato AI Platform

One OpenAI-compatible endpoint in front of six LLM providers, with routing, fallback, circuit breaking, rate limits and ₹ budgets per team.

**Live:** [dashboard](https://tomato-ai-platform-production-f8ed62e1.up.railway.app/dashboard/) and [refund agent](https://agent-production-03686743.up.railway.app), running on Groq, Gemini and OpenRouter. All six providers are checked in simulation. What it does not do is under [What is not built](#what-is-not-built).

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
5. **Look in the cache**: a question this team already asked is answered at no cost. See [The semantic cache](#the-semantic-cache).
6. **Call**: always streamed upstream, so a hung provider is noticed at the first token (4 s while other models are untried, 8 s on the last round). Nothing is sent to the caller until real content arrives, so any earlier failure falls back.
7. **Check JSON**: if the caller gave a `response_format`, the reply is validated, with one repair attempt and then a 422.
8. **Reply**, then settle the exact cost and queue a trace after the response is finished.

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
| `POST /v1/feedback` | score an earlier reply |
| `POST /api/eval/team`, `GET /api/eval/providers` | grader hooks, only with `EVAL_HOOKS_ENABLED=true` |
| `/dashboard/` | response times, spend, model health and every request; teams, keys, budgets, prompts and evals are managed here too; people sign in, see [Signing in](#signing-in) |
| `:9090/metrics` | Prometheus, private network only |

Replies contain placeholders unless `restore_pii` is set. Set `"pii": "strict"` in `tomato`, or on a team, to also hide names, addresses, dates of birth, bank accounts and passwords in English, Hinglish and Indian languages. It uses the [Kavach](https://huggingface.co/unintellect/kavach-v1) model, which the platform runs itself: the text never leaves it. It hides every name, public figures included, so it is off by default; if the model is unreachable, strict requests are refused rather than sent. Personal data inside images is not detected. A streamed request with a JSON `response_format` arrives in one piece, because JSON cannot be repaired once sent.

`logprobs` is rejected. `temperature` and `top_p` are dropped for models that refuse them, and `seed` where unsupported.

## The semantic cache

It reuses an answer when a team asks the same question again, in the same words or in others. A wrong answer costs more than a miss, so every doubt is a miss:

1. **Same setting.** Team, model or policy, system prompt, earlier turns and every parameter must match exactly. Teams can never see each other's answers.
2. **Find candidates** among the last 2,000 questions, with a table of word vectors ([potion-base-8M](https://huggingface.co/minishlab/potion-base-8M)).
3. **Rules throw out lookalikes** that differ in a number, name, quotation, negation, opposite, word order or one meaningful word: "order OD-77341" and "order OD-98210", "turn on" and "turn off".
4. **A small model decides** whether one answer serves both ([quora-roberta-base](https://huggingface.co/cross-encoder/quora-roberta-base)), asked both ways round. It must be 90% sure.

**Hindi, Hinglish and other Indian languages** take another path, because those models know only English. [EmbeddingNandi-150M](https://huggingface.co/FrontiersMind/EmbeddingNandi-150M), an open model for Indian languages, says how close two questions are, and must find them very close. Then rules written for Hindi, in both scripts, throw out lookalikes: नहीं, चालू and बंद, आज and कल, सात बजे and पांच बजे. For other Indian languages only numbers are checked, so the questions must be closer still. While the gateway is busy, all these models together get at most half of the processor; beyond that, a question is simply a miss.

Requests with tools, several choices or a temperature above 0.7 are never cached. JSON replies, long or multi-line questions, questions with images, and questions in other languages are reused only word for word.

Certainty (`cache_threshold`, 0.5 to 1) and lifetime (`cache_ttl_seconds`, one hour by default) are columns on `teams`, and can be passed to `/api/eval/team`. `"tomato": {"cache": "off"}` skips it for one request. The result is in `X-Tomato-Cache`; the dashboard shows hit rate and money saved. Hits cost ₹0 but still count towards requests per minute and token budgets. A team made through the grader hook with a budget under ₹5 starts with the cache off, because free answers would never use that budget up; pass `"cache": true` to turn it on.

**Measured on public data**, 3,000 random rows of each, at the shipped setting. "Vectors alone" is the common design: reuse when cosine similarity is at least 0.9, with the same vectors.

| Data | This cache | Vectors alone |
|---|---|---|
| Quora Question Pairs (Quora, via GLUE): real questions, 1,145 pairs the same, 1,855 not | reused 263, wrongly 9 | reused 334, wrongly 144 |
| Banking77 (PolyAI): real bank customers' questions, replayed in order | 332 answers reused, 23 labelled another intent | 647 and 51 |
| CLINC150 (Clinc): assistant requests, replayed | 255 and 5 | 313 and 8 |
| PAWS (Google): sentences reworded to mislead, 1,309 the same, 1,691 not | reused 185, wrongly 9 | reused 1,287, wrongly 1,655 |

Read these with care. The deciding model was trained on Quora data, so that row flatters it, and the threshold was raised from 0.8 to 0.9 after seeing these results. Some labels are debatable: Banking77 files "What are the fees for top ups?" and "What are the fees for top-ups?" under different intents. 

**Indian languages**, on pairs of assistant requests from [MASSIVE](https://github.com/alexa/massive) (Amazon) set aside while the rules were written. "The same" means the same intent and the same details; the others are lookalikes, each the most similar of 25 drawn at random.

| Language | Same, and reused | Lookalikes, and wrongly reused |
|---|---|---|
| Hindi, at the shipped closeness of 0.88 | 109 of 422 | 7 of 675 |
| Hinglish, at 0.88 | 22 of 422 | 1 of 675 |
| Tamil, at 0.90 | 83 of 342 | 7 of 547 |
| Bengali, at 0.90 | 108 of 425 | 10 of 680 |

Languages other than Hindi ship at 0.92, stricter than the rows for Tamil and Bengali. MASSIVE has no Hinglish, so that row is the Hindi put into English letters by a simple script, which real people do not write like; we found no better set from a recognised source.

Remembering more pays: with the last 300 questions instead of 2,000, the Banking77 replay reused 115 answers, not 332.

The price of caution is reach: about one in four rephrasings is reused, and most savings come from questions repeated word for word. To repeat the measurements, see `services/gateway/internal/cache/testdata/real.py`.

When the same question arrives while the first copy is still being answered, later copies watch the first one's reply as it streams, so a burst costs one provider call per gateway.

## Experiments

On the dashboard, try a model on real traffic before relying on it:

- **Shadow**: after a caller has been answered, the model on trial gets a copy. Nobody sees its reply; the report compares failures, speed, cost and the replies side by side. It has its own budget (`SHADOW_BUDGET_INR`, ₹100 a month) and is skipped, not queued, when 20 are running.
- **A/B**: a share of callers get the model on trial, always the same ones (by `conversation_id`, then `user`). If it fails, the usual models step in. Callers who name a model are left out.

Applications can score replies with `POST /v1/feedback {"request_id": "req_…", "score": 0.9}`. With 20 scores in each arm, the report says how likely the new model is to be better.

## Signing in

People sign in to the dashboard with an email and password, and hold one role. The server checks it on every request; anything not listed is refused.

| Role | May |
|---|---|
| Admin | everything, including people, teams, budgets and keys |
| Builder | change prompts, evals and experiments, and say which team a prompt is for; see the rest except people |
| Viewer | see the same, change nothing |
| Team member | see one team's own spend, requests and settings; write prompts for that team, which a builder puts live |

The first person signs in as `admin` with `CONSOLE_PASSWORD`, then adds others under People. That password always works, so nobody can be locked out for good, and it is what scripts and MCP clients send. New people get a one-time password and must replace it. Passwords are stored as PBKDF2 hashes, sessions last 12 hours, turning someone off works at once, eight wrong passwords from one address mean a 15-minute wait, and each change to a team or a live prompt carries the name of whoever made it. The agent has its own sign-in page, with `AGENT_PASSWORD`.

## Ask the platform (MCP)

`/dashboard/mcp` is an [MCP](https://modelcontextprotocol.io) server, so an assistant can answer "which team spent the most yesterday, and why?". It has eight tools, all read-only: spend, budgets, health, requests, prompts and experiments. Point any client that speaks streamable HTTP at it, with the platform password as a bearer token. The dashboard's Assistants page runs the same tools, without a client.

```bash
claude mcp add --transport http tomato https://<gateway>/dashboard/mcp --header "Authorization: Bearer <CONSOLE_PASSWORD>"
```

## Prompts and evals

Prompts live in a registry, not in application code. A version never changes once saved; `production` points at one of them. A prompt is shared by every team or belongs to one. To other teams, one that belongs to somebody else does not exist, in the dashboard or through the API.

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
BASE_URL=http://localhost python -m pytest -n 4 tests/conformance/test_contract.py tests/conformance/test_cache.py   # any deployment, uses the official SDK
BASE_URL=http://localhost MOCK_URL=http://localhost:18090 python -m pytest tests/conformance/test_faults.py tests/conformance/test_sharing.py tests/conformance/test_guardrails.py
BASE_URL=http://localhost MOCK_URL=http://localhost:18090 CONSOLE_PASSWORD=... python -m pytest tests/conformance/test_traces.py tests/conformance/test_registry.py tests/conformance/test_agent.py tests/conformance/test_admin.py tests/conformance/test_experiments.py tests/conformance/test_mcp.py tests/conformance/test_auth.py
```

The simulator enforces the providers' documented quirks, so a request the real API would refuse fails here too, as far as the documentation goes.

**Overhead with everything on**, 50 streams open at once, replies paced at 40 ms a word, prompts drawn at random from Banking77, two gateways and the load generator on one 4-vCPU container: p50 2.8 ms, p95 34 ms, p99 39 ms, 2,689 requests, no errors. These prompts are the cache's worst case, because so many resemble each other; most of the p95 is the question model, which gets at most 30 ms when the gateway is busy and 250 ms when it is quiet. If it is slower than that, the request goes to a provider. With replies that finish instantly, 200 new requests a second saturated the machine and p95 was 78 ms.

**Earlier baseline**, simulated provider, 50 concurrent streams for 20 s, everything including the load generator on one 4-vCPU container: p50 2.7 ms, p95 4.9 ms, p99 6.7 ms up to the first token, 5,457 requests, no errors. Pattern redaction adds about 0.3 ms per 1,000 characters. Strict mode added 22 to 29 ms at p95 with up to 19 new 170-character messages a second on 2 threads, and 62 ms with 50 users at 24 a second; repeated text is cached. These figures are from before tracing and the cache.

**With real providers**, on the live site (Railway's free plan, free AI tiers), every stream opened in the same instant with a different question and the cache off:

| Streams at once | Finished | Added by the gateway, p50 | p95 | First word, p50 | p95 | Who answered |
|---|---|---|---|---|---|---|
| 50 | 50 | 2.3 ms | 12.2 ms | 1.2 s | 2.7 s | 5 models at Groq and Google |
| 100 | 99 | 27.3 ms | 82.7 ms | 2.1 s | 5.6 s | 6 models at Groq, Google and OpenRouter |

The missing one was told that every provider was rate limiting us. One free account cannot take 50 requests at once, so these runs also show requests spreading over providers. Measured once each, on 2026-12-25; free quotas allow no more. The waiting is the providers'. At 100 the gateway passes 50 ms because that many connections open together on one small shared processor.

**On a host as small as the free one**, 1 processor and 512 MB, with the gateway, dashboard and all three models in one container, simulated provider, 60% English questions and 40% Hindi:

| Streams open at once | Added by the gateway, p50 | p95 | p99 | Failed |
|---|---|---|---|---|
| 50 | 0.9 ms | 31 ms | 32 ms | 0 of 817 |
| 100 | 0.9 ms | 31 ms | 32 ms | 0 of 1,643 |

Memory afterwards was 285 MB. The p95 is the 30 ms the cache may spend on a question when busy.

[docs/SCALING.md](docs/SCALING.md) has the load tests, what was slow and what breaks next. [docs/WALKTHROUGH.md](docs/WALKTHROUGH.md) answers the four design questions.

## What is not built

An LLM judge for open-ended answers.

Prices and model settings are in [`catalog.json`](services/gateway/internal/provider/catalog.json), read from the providers' pricing pages on 2026-12-25. Its quality scores are starting guesses until evals replace them. Departures from the original design are in [docs/CHANGES.md](docs/CHANGES.md).
