# Tomato AI Platform

One OpenAI-compatible endpoint in front of six LLM providers, with routing, fallback, circuit breaking, rate limits and ₹ budgets per team.

**Live: [start here](https://tomato-ai-platform-production-f8ed62e1.up.railway.app).** One page leads to the [dashboard](https://tomato-ai-platform-production-f8ed62e1.up.railway.app/dashboard/) and the [refund agent](https://agent-production-03686743.up.railway.app), with sign-ins and what to try. They are running on Groq, Gemini and OpenRouter. All six providers are checked in simulation. What it does not do is under [What is not built](#what-is-not-built).

## Run it

```bash
make env          # writes infra/.env with fresh secrets
make mock         # no API keys needed: every provider is simulated
curl -XPOST localhost/api/eval/team -d '{"rpm":60,"budget_inr":100}'
```

Then point any OpenAI SDK at `http://localhost/v1` with the returned key and `model="auto"`.

For real providers, add at least two keys to `infra/.env` and run `make up`. Set `SITE_ADDRESS` to a hostname that resolves to the machine and Caddy obtains a certificate. To host it on Railway instead, see [docs/DEPLOY.md](docs/DEPLOY.md).

## Try it live

| | Address | Sign in |
|---|---|---|
| Start page | [the bare address](https://tomato-ai-platform-production-f8ed62e1.up.railway.app) | none; one press there signs you in to the dashboard as a judge |
| Gateway | `https://tomato-ai-platform-production-f8ed62e1.up.railway.app` | make a key: `curl -X POST <address>/api/eval/team` |
| Dashboard | [/dashboard/](https://tomato-ai-platform-production-f8ed62e1.up.railway.app/dashboard/) | `judge` / `tomato-judge-2026`, which can look at everything and change nothing |
| Refund agent | [agent-production-03686743.up.railway.app](https://agent-production-03686743.up.railway.app) | `tomato-judge-2026` |

### A five-minute tour

1. **See a refund decided.** Open the [refund agent](https://agent-production-03686743.up.railway.app), sign in, pick **Missing item** and press **Resolve complaint**. "How it got there" shows each model call and each tool. If somebody has already tried that order, press **start it over** first.
2. **Take a provider down.** Tick **Groq** under "Pretend a provider is down", start it over and resolve it again. Another provider answers, and each step says so.
3. **Try to trick it.** **Trick** demands ₹50,000 and has nothing to act on. **Safety** is glass in a salad: no money, and a person gets the case.
4. **Look inside a request.** Press **See the trace** on any step and sign in to the dashboard, with `judge` in the Email field. It shows which models were tried and why, the cost, and the text as the provider saw it. In **Cold food** the phone number has become `[PHONE_1]`.
5. **Look around the dashboard.** **Overview**: traffic, spending and the health of each model. **Requests**: every one, refused ones too. **Teams**: budgets and rules. **Prompts → refund_triage**: which model does best, and what a right answer costs. **Experiments**: an A/B test that says how sure it is.
6. **Call it yourself**, with Groq down and a phone number in the question:

   ```bash
   URL=https://tomato-ai-platform-production-f8ed62e1.up.railway.app
   KEY=$(curl -s -X POST $URL/api/eval/team | sed 's/.*"api_key":"\([^"]*\)".*/\1/')
   curl -i $URL/v1/chat/completions -H "Authorization: Bearer $KEY" -H "X-Tomato-Chaos: fail-provider=groq" \
     -d '{"model": "auto", "messages": [{"role": "user", "content": "My number is 9876543210. Repeat it."}]}'
   ```

   `x-tomato-attempts` in the reply lists who was tried. The number comes back as `[PHONE_1]`, because no provider ever saw it.

To try the parts that change things, run it locally with `make env mock`: sign in as `admin` with `CONSOLE_PASSWORD` from `infra/.env`. Every setting is explained in [`.env.example`](.env.example).

## Feature status

| | Feature | Status |
|---|---|---|
| M1 | Chat completions, streaming, tool calls, keys per team | Live, on Groq, Google and OpenRouter. OpenAI, Anthropic and Together are built and tested against a simulator only |
| M2 | Policies, fallback, retries, circuit breaker, chaos header | Live |
| M3 | ₹ and token budgets, requests per minute, clear 429s | Live |
| M4 | Semantic cache with threshold, TTL, isolation, hit rate | Live, Hindi included. Cautious: it reuses about 1 rewording in 4 in English and 1 in 10 in Hindi, and nothing about a caller's own affairs |
| M5 | Personal data, blocked topics, JSON with one correction | Live. Strict mode also hides names and addresses |
| M6 | Prompt registry, datasets, evals, promotion | Live. The shipped set has 20 cases |
| M7 | A record per request, dashboard, alerts | Live |
| M8 | Refund agent | Live. Orders are invented and no money moves |
| G1 | Admin pages for teams, keys, budgets, policies | Live |
| G2 | Load test | Done: [numbers](#tests) with real and simulated providers |
| G3 | Shadow traffic with a comparison | Live; tested with simulated providers only |
| Bonus | MCP server | Live |
| Bonus | A/B routing with live metrics | Live; quality needs apps to send scores; tested with simulated providers only |
| Bonus | Hindi personal data | Live. Numbers in any Indian script, or said in words (नौ आठ…, nau aath…, अट्ठानवे सतहत्तर…); names in strict mode, not measured on a large Hindi set |

![The system: apps call one gateway, which calls the providers; budgets in Redis, the account of spending in Postgres, the console beside it](docs/diagrams/system.svg)

How it fits together is in [ARCHITECTURE.md](ARCHITECTURE.md). How AI was used to build it is in the [AI usage log](#ai-usage-log).

## What happens to a request

1. **Authenticate** against an in-memory snapshot of teams and keys.
2. **Guard**: phone numbers, emails, Aadhaar, PAN, UPI, cards, GSTINs and OTPs become placeholders such as `[PHONE_1]`, in any Indian script's digits, in words ("nau aath saat…", "double seven"), or read aloud ("rahul at gmail dot com"). That covers messages, tool calls, tool descriptions, JSON schemas, and a reply sent back for correction. Providers, traces and logs only ever see the placeholders. Then blocked topics: words and phrases in English, Hindi and English-letter Hindi, disguised ones too (`p0l1tics`), in user messages; 403 if one hits. Measured in [docs/EVIDENCE.md](docs/EVIDENCE.md).
3. **Admit**: atomic Redis scripts check requests per minute, then hold the likely cost against the team's month and the platform's day. The hold covers all the output the caller allows, and is raised before a dearer model or a correction is tried. Requests still running count, so many at once cannot pass a budget together.
4. **Plan**: models that support the request, ordered by the team's policy (`cheapest`, `fastest` by measured time to first token, `best`), alternating providers. Free backup providers always come last.
5. **Look in the cache**: a question this team already asked is answered at no cost. See [The semantic cache](#the-semantic-cache).
6. **Write it down**: the call gets a row in the spending ledger in Postgres *before* it is made, with the most it may cost. Whatever crashes afterwards, it is known. See [docs/design/ledger.md](docs/design/ledger.md).
7. **Call**: always streamed upstream, so a hung provider is noticed at the first token (4 s while other models are untried, 8 s on the last round). Nothing is sent to the caller until real content arrives, so any earlier failure falls back.
8. **Check JSON**: if the caller gave a `response_format`, the reply is validated, with one repair attempt and then a 422.
9. **Reply**, then close the row with the exact cost, settle the budget and queue a trace, all after the response is finished. Each is safe to repeat, so a lost connection neither loses nor doubles a charge. If a gateway dies first, the call stays on record as unresolved, and what was held for it is charged.

A separate service, `console`, moves traces from the Redis queue into Postgres and serves the dashboard. If it is down, requests are unaffected and up to about 20,000 traces wait for it; beyond that the oldest are lost. If Redis is down, a gateway keeps the last 8,000 or so in memory and sends them later. Traces are a record for people; budgets do not depend on them. Refused requests are recorded too, except those with no valid key.

| Situation | Behaviour |
|---|---|
| 429, 5xx, timeout, network, bad key at a provider | next provider |
| Every model failed | two retries with jittered backoff, then 502 |
| Provider dies mid-answer, non-streaming | falls back; the caller never notices |
| Provider dies mid-answer, streaming | error event; half an answer cannot be taken back |
| 400 from a provider | one more provider is tried, then the 400 is returned |
| Postgres down | teams with a hard budget get a 503 for anything that needs a provider, because the spending could not be recorded; cached answers and teams without one go on |
| Redis down | 503: spending cannot be checked, so nothing is sent; costs already owed are recorded when it returns |
| Redis comes back empty | each team's balance is rebuilt from the ledger before its next request is let in |
| Privacy models down or overloaded | strict requests are refused within 3 s; others continue |
| A provider says when to come back | it is not retried sooner, and not at all beyond 5 s |
| One team floods | it may hold at most half the places (`TEAM_MAX_INFLIGHT`), and is refused before its requests are read once over its rate |

**Circuit breaker**, one per model: opens at 50% failures over 20 requests in 10 s, or 5 failures in a row. Rests 5 s, doubling to 60 s. Then up to 3 live requests probe it and 2 successes close it. If every model is resting, requests are sent anyway.

**Chaos**: `X-Tomato-Chaos: fail-provider=a,b` fails those providers for that request. No provider call is made and the breaker does not count it, so tests cannot reroute other teams.

## API

| | |
|---|---|
| `POST /v1/chat/completions` | OpenAI format, plus optional `"tomato": {"policy": "best", "restore_pii": true, "conversation_id": "…"}` |
| `GET /v1/models`, `GET /v1/usage` | models; this team's spend, and how much of it providers reported, we counted, or nobody knows |
| `POST /v1/feedback` | score an earlier reply |
| `POST /api/eval/team`, `GET /api/eval/providers` | grader hooks, only with `EVAL_HOOKS_ENABLED=true` |
| `/dashboard/` | response times, spend, model health and every request; teams, keys, budgets, prompts and evals are managed here too; people sign in, see [Signing in](#signing-in) |
| `:9090/metrics` | Prometheus, private network only |

Replies contain placeholders unless `restore_pii` is set. Set `"pii": "strict"` in `tomato`, or on a team, to also hide names, addresses, dates of birth, bank accounts and passwords in English, Hinglish and Indian languages. It uses the [Kavach](https://huggingface.co/unintellect/kavach-v1) model, which the platform runs itself: the text never leaves it. It hides every name, public figures included, so it is off by default; if the model is unreachable, strict requests are refused rather than sent. The model also reads what is stored of the reply, but the caller gets the reply as the AI wrote it. No detector finds everything. Personal data inside images is not detected. A streamed request with a JSON `response_format` arrives in one piece, because JSON cannot be repaired once sent.

`logprobs` is rejected. `temperature` and `top_p` are dropped for models that refuse them, and `seed` where unsupported.

## The semantic cache

It reuses an answer when a team asks the same question again, in the same words or in others. A wrong answer costs more than a miss, so every doubt is a miss.

**First, may the answer be reused at all?** "What is your refund policy?" may. "Where is my order?", "Has my refund been processed?" and "मेरा रिफंड कब आएगा?" may not: the next person to ask is owed another answer. This is decided before anything is looked up, by what a question is about and how it asks, and no model can overrule it. Then:

1. **Same setting.** Team, model or policy, system prompt, earlier turns and every parameter must match exactly. Teams can never see each other's answers.
2. **Find candidates** among the last 2,000 questions, with a table of word vectors ([potion-base-8M](https://huggingface.co/minishlab/potion-base-8M)).
3. **Rules throw out lookalikes** that differ in a number, name, quotation, negation, opposite, word order or one meaningful word: "order OD-77341" and "order OD-98210", "turn on" and "turn off".
4. **A small model decides** whether one answer serves both ([quora-roberta-base](https://huggingface.co/cross-encoder/quora-roberta-base)), asked both ways round. It must be 90% sure, or 95% if the two write a name differently, as in "SAP HANA" and "sap hana".

**Hindi, Hinglish and other Indian languages** take another path, because those models know only English. [EmbeddingNandi-150M](https://huggingface.co/FrontiersMind/EmbeddingNandi-150M), an open model for Indian languages, says how close two questions are, and must find them very close. Then rules throw out lookalikes: नहीं, चालू and बंद, आज and कल, सात बजे and पांच बजे. Above all, neither question may have a **detail** that the other lacks: "turn off the light in the kitchen" is not "turn off the light". Which words are never a detail ("please", "tell me") was learned for Hindi, Tamil, Telugu, Kannada, Malayalam, Bengali and Urdu from the requests people make. In other Indian languages every word counts as one. While the gateway is busy, all these models together get at most half of the processor; beyond that, a question is simply a miss.

Requests with tools, several choices or a temperature above 0.7 are never cached. JSON replies, long or multi-line questions, questions with images, and questions in other languages are reused only word for word.

Certainty (`cache_threshold`, 0.5 to 1) and lifetime (`cache_ttl_seconds`, one hour by default) are columns on `teams`, and can be passed to `/api/eval/team`. `"tomato": {"cache": "off"}` skips it for one request. The result is in `X-Tomato-Cache`; the dashboard shows hit rate and money saved. An answer to a question about now ("today", "latest", "अभी") is kept for a minute at most. `X-Tomato-Cache-Skip` says why a request did not use the cache, and the request's page on the dashboard shows the closest earlier question and why it was not good enough. Hits cost ₹0 but still count towards requests per minute and token budgets. A team made through the grader hook with a budget under ₹5 starts with the cache off, because free answers would never use that budget up; pass `"cache": true` to turn it on.

**Measured on public data**, 3,000 random rows of each, at the shipped setting. "Vectors alone" is the common design: reuse when cosine similarity is at least 0.9, with the same vectors.

| Data | This cache | Vectors alone |
|---|---|---|
| Quora Question Pairs (Quora, via GLUE): real questions, 1,145 pairs the same, 1,855 not | reused 286, wrongly 11 | reused 334, wrongly 144 |
| The same, 13,784 pairs never used while the rules were made | reused 1,281, wrongly 68 | reused 1,589, wrongly 764 |
| Banking77 (PolyAI): 3,000 real bank customers' questions, replayed in order, 1,056 of them about the caller's own affairs | 190 answers reused, 5 labelled another intent | 647 and 51 |
| CLINC150 (Clinc): 3,000 assistant requests, replayed, 397 of them about the caller's own affairs | 203 and 4 | 313 and 8 |
| PAWS (Google): sentences reworded to mislead, 1,309 the same, 1,691 not | reused 229, wrongly 11 | reused 1,287, wrongly 1,655 |

| Medical Question Pairs (Curai): written and judged by doctors, 1,524 the same, 1,524 not, looked at once | reused 74, wrongly 3 | reused 115, wrongly 9 |

Read these with care. The deciding model was trained on Quora data, so that row flatters it, and the threshold was raised from 0.8 to 0.9 after seeing these results. Some labels are debatable: Banking77 files "What are the fees for top ups?" and "What are the fees for top-ups?" under different intents. 

**Indian languages**: 4,000 requests to an assistant in each, from [MASSIVE](https://github.com/alexa/massive) (Amazon), kept aside while the rules were made. Each may be answered with the answer to one before it. Many are alike, so this is a hard test.

| Language | Reused | Wrongly |
|---|---|---|
| Hindi | 368 | about 17 (4.6%) |
| Tamil | 160 | about 4 |
| Telugu | 98 | none found |
| Kannada | 124 | about 2 |
| Malayalam | 142 | about 3 |
| Bengali | 182 | about 2 |
| Urdu | 115 | about 1 |

"Wrongly" was counted by reading, because MASSIVE's own marks cannot be trusted here: its translators put Dhaka for both New York and London, so the same question is filed as two. Every pair that it files as different, 146 in all, was judged again while the rules were being made; the others were taken as right. **No person has checked this yet.** Hinglish was not measured: no recognised source has it.

This replaced rules that reused three to four times as much, and in Hindi were wrong about one time in four on such requests. [The log of experiments](docs/EXPERIMENTS.md#a-limit-for-each-language) has the whole story.

Remembering more pays: with the last 300 questions instead of 2,000, the Banking77 replay reused 115 answers, not 332 (measured before personal questions were left out).

The price of caution is reach: about one in four rephrasings is reused in English, about one in ten in Hindi, and most savings come from questions repeated word for word. To repeat the measurements, see `real.py` and `languages.py` in `services/gateway/internal/cache/testdata`.

When the same question arrives while the first copy is still being answered, later copies watch the first one's reply as it streams, so a burst costs one provider call per gateway.

## Experiments

On the dashboard, try a model on real traffic before relying on it:

- **Shadow**: after a caller has been answered, the model on trial gets a copy. Nobody sees its reply; the report compares failures, speed, cost and the replies side by side. It has its own budget (`SHADOW_BUDGET_INR`, ₹100 a month) and is skipped, not queued, when 20 are running.
- **A/B**: a share of callers get the model on trial, always the same ones (by `conversation_id`, then `user`). If it fails, the usual models step in. Callers who name a model are left out.

Applications can score replies with `POST /v1/feedback {"request_id": "req_…", "score": 0.9}`. Once 20 callers in each arm have sent one, the report gives the difference in quality as a range, and says "better", "worse", "equally good" or "not settled yet, about 900 more callers would do".

You may look at it as often as you like. The usual test is only right if one looks once, at a time fixed beforehand: checked every 20 scores, it named a winner between two *equal* models in 57 to 65% of simulated tests. Ours did in at most 4.5%, and still found a real difference of 10 points in 98% or more. Several scores from one caller count as one opinion, and if callers were not split as asked, the report says not to trust it. See [docs/EVIDENCE.md](docs/EVIDENCE.md#5-ab-tests-that-can-be-checked-at-any-time).

## Signing in

People sign in to the dashboard with an email and password, and hold one role. The server checks it on every request; anything not listed is refused.

| Role | May |
|---|---|
| Admin | everything, including people, teams, budgets and keys |
| Builder | change prompts, evals and experiments, and say which team a prompt is for; see the rest except people |
| Viewer | see the same, change nothing |
| Team member | see one team's own spend, requests and settings; write prompts for that team, which a builder puts live |

The first person signs in as `admin` with `CONSOLE_PASSWORD`, then adds others under People. That password always works, so nobody can be locked out for good, and it is what scripts send. Assistants have keys of their own, below. New people get a one-time password and must replace it. Passwords are stored as PBKDF2 hashes, sessions last 12 hours, turning someone off works at once, eight wrong passwords from one address mean a 15-minute wait, and each change to a team or a live prompt carries the name of whoever made it. The agent has its own sign-in page, with `AGENT_PASSWORD`.

## Ask the platform (MCP)

`/dashboard/mcp` is an [MCP](https://modelcontextprotocol.io) server, so an assistant can answer "which team spent the most yesterday, and why?". It has eight tools, all read-only: spend, budgets, health, requests, prompts and experiments. An admin makes a key for each assistant on the dashboard's Assistants page, which also shows the command to connect it. A key opens this and nothing else, can be limited to totals without any prompt or reply, runs out by itself, and can be replaced or cancelled alone. The platform password does not work here. The same page runs the tools without a client.

```bash
claude mcp add --transport http tomato https://<gateway>/dashboard/mcp --header "Authorization: Bearer <assistant key>"
```

## Prompts and evals

Prompts live in a registry, not in application code. A version never changes once saved; `production` points at one of them. A prompt is shared by every team or belongs to one. To other teams, one that belongs to somebody else does not exist, in the dashboard or through the API. Who wrote each version, put it live or gave it to another team is on record.

```json
{"model": "auto", "messages": [], "tomato": {"prompt": {"slug": "refund_triage",
  "variables": {"complaint": "Biryani was cold", "minutes_late": 10, "hours_since_delivery": 1}}}}
```

Missing, extra or wrongly typed variables are a 400. The version used is in the `X-Tomato-Prompt` header and on the trace.

Evals run the same cases through several versions and models, with fallback off, and report accuracy, latency, cost and cost per right answer. A case is right when the whole reply, or every listed field, is what was expected; `"match": "contains"` asks only that a text appear, and "not approved" does not contain "approved".

Test cases are read, edited, imported and downloaded on the dashboard, under **Evals → Test cases**. An import takes CSV or JSON with any column names: you say which columns are inputs, expected answers or notes. Fields are not limited. Anything the prompt takes can be an input, and any field of the reply can be checked, by a path such as `order.items.0.name` if it is nested. Where exact answers do not fit, a rule can stand in, for a field or the whole reply:

| Rule | Holds when the reply |
|---|---|
| `{"$contains": ["refund", "₹420"]}` | has all of these |
| `{"$any": ["sorry", "माफ़"]}` | has at least one |
| `{"$not_contains": "guarantee"}` | has none |
| `{"$one_of": ["LATE", "QUALITY"]}` | is one of these |
| `{"$min": 1, "$max": 500}` | is a number in the range |
| `{"$matches": "^OD-"}` | matches the expression |
| `{"$min_words": 5, "$max_words": 40}` | is this long |
| `{"$exists": false}` | leaves the field out |

Cases that do not fit the prompt's variables are refused before any call is made.

Going live needs at least 20 cases, and a new version that comes out ahead of the live one in 95% of 10,000 repeated draws from them (more when several are tried at once), or that is cheaper and at worst 5 points less accurate. That is a rule of thumb about these cases, not a probability of being better in general. Otherwise a person must give a reason, which is kept. A change reaches every gateway in under a second, with no deploy.

### Which model gets a prompt

Models are good at different things, so every finished eval keeps a score for each model on each prompt version, in `prompt_scores`: right answers, broken JSON, failures to answer, speed, and cost. A request that uses a tested prompt is ordered by them, first choice and stand-ins alike:

1. Models within 10 points of the best one. Among these the team's policy decides: `cheapest` by **cost per right answer**, `fastest` by time to the first word, `best` by share right.
2. Models not tested, in the usual order.
3. Models known to do it worse.
4. Free backup models.

A model needs 20 cases, tested in the last 30 days, to count. `X-Tomato-Ranked-By: evals` marks requests ordered this way. A dearer stand-in is only tried if the team's budget covers it. Requests that do not use a registry prompt go by policy alone, as before.

A prompt can have its own test cases. Each new version is then tested by itself against the live one, on two models of different providers, reusing the live version's recent answers. `AUTO_EVAL_CALLS_PER_DAY` (240) limits this, with at most a quarter of them to any one model, because free quotas are small. What does not fit waits for the next day. **Test every model**, on the prompt's page, does the rest.

Four example prompts ship with test cases, and are tested by themselves once the platform runs: `refund_triage`, `support_routing`, `review_insights` and `order_status_reply`. On 2026-12-27, with real models, 20 cases each. We wrote both the prompts and the cases, in English, Hindi and Hinglish, so this shows that the tooling works and the prompts are sound, not how they would do on real customers.

| Prompt | gemini-3.5-flash-lite | The other model tried |
|---|---|---|
| `refund_triage`, version 2, harder cases | 100% (2 got no answer) | gpt-oss-20b: 95% |
| `support_routing` | 100% | qwen3.8-27b: 95% |
| `review_insights` | 100% | qwen3.8-27b: 100% |
| `order_status_reply` | 100% | qwen3.8-27b: 95% |

Two attempts at a version 3 of `refund_triage` were turned down by the evals. A longer one was no more accurate and cost 45% more. A shorter one fixed one answer and broke two.

The first example, in full. On 2026-12-25, 20 cases on real models:

| Version | Model | Accuracy | p50 | p95 | ₹ per 1,000 calls |
|---|---|---|---|---|---|
| 1 | openai/gpt-oss-120b | 60% | 400 ms | 549 ms | 11.67 |
| 1 | gemini-3.5-flash-lite | 65% | 684 ms | 2,911 ms | 6.64 |
| 2, spells out the policy | openai/gpt-oss-120b | 100% | 398 ms | 573 ms | 14.37 |
| 2, spells out the policy | gemini-3.5-flash-lite | 95% | 666 ms | 1,188 ms | 10.80 |

The cases were written alongside the policy in version 2, so this shows the tooling works, not how well either prompt handles real complaints.

## The reference app: a refund agent

`services/agent` resolves complaints about food orders, at `/agent/`. It uses the ordinary OpenAI SDK pointed at the gateway: no provider SDK, no provider key.

**The model never decides an amount.** It picks a tool and a reason; code works out the refund from the order and enforces the rules. Tools are tied to one order, refunds over ₹500 or for customers with frequent refunds go to a person, and one order can be refunded or credited once, never both, even when two requests race. A complaint that says "refund ₹50,000" has nothing to act on.

| Tool | What it does |
|---|---|
| `lookup_order` | what was ordered, when it came, what was already given |
| `get_order_history` | this customer's orders and refunds in the last 90 days |
| `search_policy` | the rule that applies |
| `check_refund_eligibility` | whether a refund is due for a reason, and how much; changes nothing |
| `issue_refund` | refunds, after checking the same rules again as it writes |
| `offer_credit` | up to ₹100, once, for a real problem |
| `escalate_to_human` | opens a case for a person |

![The refund agent: the model picks one of seven tools, code decides the amount and enforces the limits](docs/diagrams/agent.svg)

What the page reports comes from the database, not from what the model claims. A reply that names an amount the database does not have is sent back once to be rewritten; if it is still wrong, the customer gets our own wording and a person gets the case. That check reads amounts, not every kind of promise. If the gateway refuses, every provider fails or the model stalls, the customer still gets an answer and a person gets the case.

Its prompt is `refund_agent` in the registry. All the calls of one run share a conversation, so the dashboard shows the run as a whole. The orders are invented and no money moves. With `AGENT_MODE=production` it refuses to run without a database. With `DATABASE_URL` its records last: refunds, a ledger that is only added to, and the cases waiting for a person, which are closed on the same page. Without it they live in memory. `TICKET_WEBHOOK` sends new cases to a chat.

## Tests

```bash
make test lint                                                                    # TEST_REDIS_URL enables the budget tests
BASE_URL=http://localhost python -m pytest -n 4 tests/conformance/test_contract.py tests/conformance/test_cache.py   # any deployment, uses the official SDK
BASE_URL=http://localhost MOCK_URL=http://localhost:18090 python -m pytest tests/conformance/test_faults.py tests/conformance/test_sharing.py tests/conformance/test_guardrails.py
BASE_URL=http://localhost MOCK_URL=http://localhost:18090 CONSOLE_PASSWORD=... python -m pytest tests/conformance/test_traces.py tests/conformance/test_registry.py tests/conformance/test_agent.py tests/conformance/test_admin.py tests/conformance/test_experiments.py tests/conformance/test_mcp.py tests/conformance/test_auth.py tests/conformance/test_edges.py
tests/topology.sh       # the single container of a small host: crashes, outages, a clean stop, backup and restore
```

The simulator enforces the providers' documented quirks, so a request the real API would refuse fails here too, as far as the documentation goes.

**Overhead with everything on**, 50 streams open at once, replies paced at 40 ms a word, prompts drawn at random from Banking77, two gateways and the load generator on one 4-vCPU container: p50 2.8 ms, p95 34 ms, p99 39 ms, 2,689 requests, no errors. These prompts are the cache's worst case, because so many resemble each other; most of the p95 is the question model, which gets at most 30 ms when the gateway is busy (and 500 ms when it is quiet, as a repeat found saves a longer call). If it is slower than that, the request goes to a provider. With replies that finish instantly, 200 new requests a second saturated the machine and p95 was 78 ms.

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

## AI usage log

I built this with AI assistants, which wrote most of the code under my direction. The decisions were mine. Among those that shaped it most:

- a model for personal data, not patterns alone, and strict privacy on the live site
- a Hindi-capable cache with a ready-made model, judged on public datasets from recognised sources
- load tests with real providers, at 50 and 100 streams
- sign-in with roles, and prompts that belong to teams
- models chosen by eval results and cost per right answer, not by list price

The full list, what each decision changed, the faults I found, and the mistakes the AI made are in [docs/AI_USAGE.md](docs/AI_USAGE.md). The alternatives behind each technical choice are in [docs/DECISIONS.md](docs/DECISIONS.md), and ideas that were tried and left out in [docs/EXPERIMENTS.md](docs/EXPERIMENTS.md).

## Limits

- **Evals check exact answers.** Open-ended writing would need a model or a person to judge it, and the shipped set of 20 cases is an example, not a benchmark.
- **Costs are calculated**, from list prices, a fixed exchange rate and the usage providers report. They are not invoices: no taxes, discounts or price changes since the catalogue was read.
- **A request with no output limit** is held at 512 tokens, so it can cost more than was held. Budgets stop the next request, not one already running. One request may always run on whatever budget is left, or the last rupee could never be spent.
- **Quality scores** behind `best` are set by hand in the catalogue. They only decide where a prompt has not been tested; see [which model gets a prompt](#which-model-gets-a-prompt).
- **Unknown model names** are routed by policy, as the brief asks. Set `"fallback": false` to insist on a model.
- **One region, one database, no paid support.** See [docs/RUNBOOK.md](docs/RUNBOOK.md) for alerts, backups and what to do when something breaks, and [SECURITY.md](SECURITY.md) for what is and is not defended against.

Prices and model settings are in [`catalog.json`](services/gateway/internal/provider/catalog.json), read from the providers' pricing pages on 2026-12-25. Departures from the original design are in [docs/CHANGES.md](docs/CHANGES.md).
