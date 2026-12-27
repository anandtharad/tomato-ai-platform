# Architecture

An OpenAI-compatible gateway in front of several AI providers, a control plane beside it, and a refund agent that uses it like any other customer.

```mermaid
flowchart LR
  App[Product teams<br/>OpenAI SDK] --> GW
  Agent[Refund agent<br/>Python] --> GW
  subgraph Hot path
    GW[Gateway, Go<br/>keys, privacy, limits,<br/>cache, routing] <--> R[(Redis<br/>budgets, rates,<br/>cache, queue)]
    GW <--> M[Model service, Python<br/>names, Hindi vectors]
  end
  GW --> P1[Groq]
  GW --> P2[Google]
  GW --> P3[OpenRouter]
  GW -. records .-> R
  R -. stream .-> C[Console, Go<br/>dashboard, evals,<br/>alerts, MCP]
  C <--> DB[(Postgres<br/>teams, prompts,<br/>ledger,<br/>records, scores)]
  GW -- a row before each call --> DB
  DB -. changes, under a second .-> GW
  C -- evals --> GW
  People[People and assistants] --> C
```

Solid lines carry requests. Dotted ones happen in the background: if the console stops, requests are still answered. If Postgres stops, teams with a hard budget get only cached answers, because their spending could not be written down.

| Service | Runs as | Why it is separate |
|---|---|---|
| Gateway | Go; add copies for more load | it is on every request, so it keeps teams, keys and prompts in memory, and waits for the database only to write down a call before making it |
| Console | Go | records, dashboard, evals and alerts must not slow a request |
| Model service | Python | the privacy and Hindi models; each request that needs one waits a bounded time |
| Refund agent | Python, FastAPI | an ordinary customer of the gateway, with no provider key |

On Railway the gateway, console and model service share one container, to fit a small plan. Docker Compose runs them apart, with two gateways. Both are tested on every change.

## One request

1. Check the key, in memory. Refuse at once if its rate is already used up.
2. Replace personal data. Check blocked topics.
3. Hold the likely cost against the team's month and the platform's day, in Redis.
4. Look for an earlier answer to the same question.
5. Order the models by the team's policy, and by eval scores if the prompt has been tested. Write the first call in the ledger and make it; on failure, the same with the next.
6. Check JSON, with one correction. Stream the reply.
7. **The hot path ends with the last byte sent.** Then: close the row and settle the real cost, keep the answer, queue the record, send any shadow copy.

## Data model

Postgres. The main tables:

```mermaid
erDiagram
  teams ||--o{ api_keys : has
  teams ||--o{ prompt_owners : "may own"
  teams ||--o{ experiments : "may run"
  teams ||--o{ console_users : "team members"
  prompt_versions ||--o{ prompt_labels : "live version"
  prompt_versions ||--o{ prompt_scores : "how each model does"
  prompt_tests }o--|| datasets : "tested on"
  eval_runs ||--o{ eval_results : answers
  eval_runs }o--|| datasets : "copy of cases"
  teams { text slug  text policy  bigint budget_micro  bool pii_strict  bool cache_enabled }
  api_keys { text key_id  bytea secret_hmac  int rpm }
  prompt_versions { text slug  int version  jsonb body  text who }
  prompt_scores { text model  int correct  int bad_json  int p50_ms  bigint cost_micro }
  traces { text request_id  text team  text model  int status  bigint cost_micro  jsonb attempts  text experiment }
```

- **A prompt version never changes.** `production` is a label that points at one, so going live or back is one row.
- **Records** (`traces`) are kept for 14 days, their text for 3. `rollups` holds running totals, so the dashboard does not count records.
- **Money spent** is in `ledger`: one row for each provider call, written before it is made and closed once. The database itself refuses to change or delete it. Budgets in Redis are a copy that can be rebuilt. See [the design](docs/design/ledger.md).
- **History** is only added to: `prompt_moves`, `prompt_handovers`, `team_changes`.
- **Money** is in millionths of a rupee, as whole numbers.

Redis holds what must be fast or shared between gateways: `bud:{team}:month` (spent and held), `day:{platform}:date`, `rl:{team}:key`, `cache:e:` and `cache:q:` (answers and questions, by team), and the stream `stream:traces`. The agent keeps orders, refunds, tickets and a ledger in its own schema, `refund_agent`.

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
