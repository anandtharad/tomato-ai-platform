# Architecture

An OpenAI-compatible gateway in front of several AI providers, a control plane beside it, and a refund agent that uses it like any other customer.

![The system: apps call one gateway, which calls the providers; budgets in Redis, the account of spending in Postgres, the console beside it](docs/diagrams/system.svg)

Red lines are on the way of a request. Dashed ones happen in the background: if the console stops, requests are still answered. If Postgres stops, teams with a hard budget get only cached answers, because their spending could not be written down.

| Service | Runs as | Why it is separate |
|---|---|---|
| Gateway | Go; add copies for more load | it is on every request, so it keeps teams, keys and prompts in memory, and waits for the database only to write down a call before making it |
| Console | Go | records, dashboard, evals and alerts must not slow a request |
| Model service | Python | the privacy and Hindi models; each request that needs one waits a bounded time |
| Refund agent | Python, FastAPI | an ordinary customer of the gateway, with no provider key |

On Railway the gateway, console and model service share one container, to fit a small plan. Docker Compose runs them apart, with two gateways. Both are tested on every change.

## One request

![One request: eight steps, where each can end early, and what happens after the last byte](docs/diagrams/request.svg)

1. Check the key, in memory. Refuse at once if its rate is already used up.
2. Replace personal data. Check blocked topics.
3. Hold the likely cost against the team's month and the platform's day, in Redis.
4. Look for an earlier answer to the same question.
5. Order the models by the team's policy, and by eval scores if the prompt has been tested. Write the first call in the ledger and make it; on failure, the same with the next.
6. Check JSON, with one correction. Stream the reply.
7. **The hot path ends with the last byte sent.** Then: close the row and settle the real cost, keep the answer, queue the record, send any shadow copy.

## Data model

Postgres. The main tables:

![The main tables in Postgres, in four groups, and the refund agent's own schema](docs/diagrams/data.svg)

- **A prompt version never changes.** `production` is a label that points at one, so going live or back is one row.
- **Records** (`traces`) are kept for 14 days, their text for 3. `rollups` holds running totals, so the dashboard does not count records.
- **Money spent** is in `ledger`: one row for each provider call, written before it is made and closed once. The database itself refuses to change or delete it. Budgets in Redis are a copy that can be rebuilt. See [the design](docs/design/ledger.md).
- **History** is only added to: `prompt_moves`, `prompt_handovers`, `team_changes`.
- **Money** is in millionths of a rupee, as whole numbers.

Redis holds what must be fast or shared between gateways: `bud:{team}:month` (spent and held), `day:{platform}:date`, `rl:{team}:key`, `cache:e:` and `cache:q:` (answers and questions, by team), and the stream `stream:traces`. The agent keeps orders, refunds, tickets and a ledger in its own schema, `refund_agent`.

## The refund agent

![The refund agent: the model picks one of seven tools, code decides the amount and enforces the limits, and the page shows what the database says](docs/diagrams/agent.svg)

The model chooses what to do and gives a reason. It has no way to name an amount or another order. `check_refund_eligibility` applies the same rules as `issue_refund` and changes nothing. It is an answer, not a promise: `issue_refund` checks again, in the same transaction that writes the refund.

## Trade-offs

| Chose | Over | Gave up |
|---|---|---|
| Go for the gateway | Python | a second language in the repository, for many streams at little cost |
| Settings in memory, pushed on change | reading them for each request | a change takes up to a second |
| Refuse when Redis is away | letting requests through | availability, so that a budget is a budget |
| Hold cost before the call | counting afterwards | a little budget is tied up while requests run |
| Write each call in Postgres before making it | Redis alone | 1 ms for a typical request, and spending stops when Postgres does |
| Fall back only before the first word | switching mid-answer | a stream that breaks halfway ends in a clear error |
| Rules and a second model decide on reuse | similarity alone | most rewordings are missed; far fewer wrong answers |
| Records in Postgres | ClickHouse | enough for thousands a second, not for years of history |
| Redis Streams | Kafka | the oldest records are lost if nobody reads 20,000 of them |
| Our own small models | a paid API | about 300 MB of memory; no text leaves for checking |
| Everything in one container on Railway | a service each | they share one failure and one processor |

More: [every decision and its alternatives](docs/DECISIONS.md), [how each choice differs from the first plan](docs/CHANGES.md), [load tests and what breaks first](docs/SCALING.md), [the four walkthrough questions](docs/WALKTHROUGH.md).
