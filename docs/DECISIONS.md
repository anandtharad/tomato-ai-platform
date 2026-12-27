# Decisions

What was chosen, over what, and what would be different otherwise. Numbers are measured unless marked as an expectation.

## The gateway

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **Go** | thousands of open streams on little memory, one small program | Python, Node | Python is quicker to write, and would need several processes and more memory for the same streams (expected, not measured) |
| **OpenAI's format for everyone** | teams change one address in the SDK they use | our own API | every team would have to rewrite its calls |
| **Teams, keys and prompts in memory**, pushed when they change | a request never waits for the database, and is answered when it is down | reading them for each request | more delay on each request (expected, not measured), and a database outage would stop everything |
| **Always stream from the provider** | a dead provider is noticed at the first word | passing plain calls through | a hang would be found only at the end |
| **Fall back only before the first word is sent** | half an answer cannot be taken back | switching mid-answer | callers would get two answers joined together |
| **A breaker per model**: 5 failures in a row, or half of 20 | works at low traffic too | a percentage alone | with few requests a dead model would never be rested |
| **Policy first, then eval scores** | models differ by task; the cheapest price is not the cheapest right answer | list price alone | `refund_triage` version 1 on the cheapest model was right 45% of the time on the live site |

## Money

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **Hold the likely cost before the call, settle after** | many requests at once cannot overspend together | counting afterwards | in a test, 50 requests got in against a cap that fits 2 |
| **Refuse when Redis is away** | a budget that opens when it cannot be checked is not a budget | letting requests through | better uptime, and unlimited spending during an outage |
| **Settling can be repeated safely** | networks lose replies | trying once | a lost reply charged a request twice; a failed one was never recorded |
| **Whole numbers, in millionths of a rupee** | no rounding drift | decimals | totals that do not add up |

## The cache

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **Similarity finds candidates; rules and a second model decide** | "turn on" and "turn off" look alike to similarity | similarity alone, the usual design | on 3,000 Quora pairs: 334 reused and 144 wrong, against 263 and 9 |
| **Would rather miss** | a wrong answer costs more than a repeat | a lower bar | more savings, more wrong answers. We reuse about 1 rewording in 4 |
| **EmbeddingNandi for Indian languages** | made for them, open, small enough | the English model, or training one | the English model was wrong 1,992 times out of 2,741 on Hindi; training would need data and upkeep |
| **Models inside our server** | no extra call, and nothing leaves | a paid embedding API | another provider to depend on, and each question sent outside |

## Privacy

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **Replace before anything else happens** | logs, cache and providers never see it | cleaning the logs | the provider would still have it |
| **Patterns always, a model on request** | patterns are instant and sure for numbers; names need a model | one of the two | patterns alone miss names; the model alone adds delay to every request and hides names that are needed |
| **Strict mode refuses if it cannot check** | a promise that fails silently is worse than an error | sending anyway | names leaking exactly when something is broken |

## Prompts and evals

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **Versions never change; a label says which is live** | going live or back is one step, under a second | editing in place | nobody could say what ran yesterday |
| **Going live needs evidence, or a stated reason** | stops changes that only look better | trust | our own two rewrites of `refund_triage` would have shipped: one cost 45% more for nothing, the other was worse |
| **Exact marking and rules** | repeatable, and free | an AI as judge | could mark tone, but costs a call for each answer and can be wrong itself |

## Data and hosting

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **Postgres for records** | already there, and enough | ClickHouse | better at years of history, and alone needs more memory than our whole deployment |
| **Redis Streams as the queue** | already there | Kafka | nothing lost in a long outage, for one more system to run |
| **One container on Railway** | the free plan allows no more | a service each | the parts could fail and grow separately, which Docker Compose shows |
| **Weights read from disk as needed** | the models fit beside the gateway in 512 MB | loading them whole | about 200 MB more, close to the limit of this plan |

## The refund agent

| Chosen | Why | Instead of | What the other choice would have meant |
|---|---|---|---|
| **The model names a reason; code decides the amount** | it cannot be talked into money | the model naming a sum | "refund me ₹50,000" would have something to act on |
| **Code decides what is a safety case** | a model once called glass in a salad a quality problem, and refunded it | trusting the model | illness handled as a refund |
| **Anything unclear goes to a person** | a wrong refund is worse than a wait | always deciding | faster, and wrong when it matters |
