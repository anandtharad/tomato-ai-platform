# Scale: what was measured, and what breaks next

Everything here was measured on 2026-12-25, before the spending ledger (its cost is [below](#with-the-spending-ledger)), on one 4-vCPU container that also ran the simulated providers, the load generator, Postgres and Redis. Providers were simulated, with replies lasting about 1.2 s. Real providers will hit their own limits long before these numbers. To repeat: `go run ./cmd/loadtest -h` in `services/gateway`.

## What one machine does

| Load | Result |
|---|---|
| 50 streams at once | 1.5 ms added at p50, 2.0 ms at p95 |
| 1,000 streams, one gateway | 815 replies a second, 5.7 ms added at p95, no failures |
| 2,000 streams, one gateway | 1,517 replies a second, 130 ms added at p95, no failures; the machine is full |
| Gateway held to one core, 400 streams | 328 replies a second, 5.9 ms added at p95 |
| Gateway held to one core, 800 streams | about 610 replies a second; p95 from 43 to 208 ms between runs. This is the edge |
| Two gateways, one core and 800 streams each | 1,254 replies a second together: twice one gateway |

Gateways share nothing but Redis and Postgres, so capacity is added by adding gateways. Plan for about 400 open streams per core.

These prompts were mostly distinct. Prompts that resemble each other also use the cache's question model: with real bank questions at 50 streams, p95 was 34 ms (see the README).

## With the spending ledger

Since 2026-12-27 each call is written to Postgres before it is made. The same machine, with Postgres on it too, no cache:

| Streams at once | A reply lasts | Without the ledger, p95 | With it, p95 | Replies a second |
|---|---|---|---|---|
| 50 (made-up questions) | 1.2 s | 1.1 ms | 2.9 ms | 41 |
| 50 (bank questions, cache on) | 0.5 s | 2 to 5 ms | 4 to 8 ms | 102 |
| 400 | 0.5 s | 3.3 ms | 10.2 ms | 807 |
| 500 | 1.2 s | not measured | 5.8 ms | 408 |
| 1,000 | 1.2 s, as in the table above | 5.6 ms | 19.5 ms | 814 |
| 1,000 | 0.5 s | 36 ms | 79 ms | 1,823 |

No request failed. What counts is replies a second, more than streams. At 1,800 of them the processor is full, and Postgres takes its share of it. On a machine of its own it would not. Rows that arrive together share one commit, which is why this holds at all: about 1,800 rows a second are opened and closed.

A row takes about 0.9 KB with its indexes. They are kept for 13 months.

## What was slow, and what changed

Each came from a profile or a measurement, not a guess.

| Found | Cause | Change | Before | After |
|---|---|---|---|---|
| Cache lookup was 31% of gateway CPU | 300 past questions fetched from Redis for every request, and rules re-run on each | questions kept in memory, only new ones fetched; a fingerprint rejects most lookalikes with one comparison | 19.9 ms p95 at 800 streams | 6.9 ms |
| Redis sent 29 KB per request | the same | the same | 188 MB in a 12 s run | 4 MB |
| Comparing questions one value at a time | plain code | AVX2 assembly, checked against the plain version in tests | 340 µs for 2,000 questions | 21 µs |
| Question model queued requests | one at a time, everyone waited | never queues; 30 ms limit when busy | 141 ms p95 with real questions | 34 ms, at a realistic reply speed |
| Overview read every trace | percentiles over raw rows | running totals updated with each batch of traces | 5.6 s at a million traces | 0.26 s |
| 609 MB at 2,000 streams | 16 KB read buffer per stream, no memory ceiling | 4 KB buffers, `GOMEMLIMIT` | 609 MB | 498 MB |
| 79 to 94 ms p95 on one processor | the runtime and the models each started threads for the whole host, and the container was frozen whenever it used up its allowance | read the allowance and start that many; when busy, models get half of it | 79 to 94 ms | 31 ms |
| Hindi lookups stalled for seconds after 100 streams | requests the gateway had given up on still waited in the model service | a few at a time, and late ones are refused | up to 7.6 s | 50 ms |
| One Redis for all teams | the platform's daily total sat in every budget script | a script of its own, sent alongside the team's | one node only | teams can be spread over a Redis Cluster |

Sending budget scripts in batches helped less than hoped: 16% less Redis CPU and 8% more throughput in a direct test. Profile-guided compilation made no difference we could measure.

## Paying less at scale

- **Same question at the same moment**: requests share one reply as it streams. 40 identical requests over two gateways made at most 2 provider calls.
- **Same question later**: the semantic cache, at ₹0.
- **Routing** picks the cheapest model that can serve the request, and fails over without a second full wait.
- **Budgets** hold an estimate before the call, so a burst cannot overspend a team. The platform's daily cap works the same way. It is one number for everybody, so with a cap set, one Redis node takes part in every request; without one (`GLOBAL_DAILY_CAP_INR=-1`), none does.

## What breaks first at 10 times the load

Taking 50 streams as today's load, 10 times is 500 streams: about 400 replies a second. One gateway on this machine already does more, so nothing breaks: it adds 5.8 ms at p95. In the order they would go beyond that:

1. **Provider limits.** Groq's free tier allows 100 requests a day per model. Paid tiers have limits too. The breaker and fallback spread the load; only more quota removes the limit.
2. **Gateway CPU**, at about 600 replies a second per core. Add gateways.
3. **Redis**, whose single thread spends 121 µs on a request (budgets and traces), so about 8,000 requests a second. Split teams over a cluster; nothing crosses teams but the platform's daily cap, which then needs either a node of its own or a share for each gateway.
4. **Trace storage.** Postgres kept up with 1,487 traces a second, the most we could send. The table is the problem: at that rate it grows by 128 million rows a day. The totals do not depend on it, so the next step is to keep every failure and a sample of the rest, and to split the table by day so old days are dropped rather than deleted. Not built.
5. **The overview**, once thousands of teams are active each minute, because it reads a row per team.
