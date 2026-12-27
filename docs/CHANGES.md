# Where the build departs from the plan

| Plan | Built | Why |
|---|---|---|
| gpt-4.1, Claude 4.5, Gemini 2.x, Llama on Groq | current models | several were retired or repriced by December 2026 |
| Bespoke Gemini adapter | Google's OpenAI-compatible endpoint | one less adapter; quirks are flags in the catalog |
| JSON on Claude by prefill | native structured outputs | prefill is now rejected |
| Budget hold released by a key's TTL | holds tracked one by one, expired ones swept | the TTL would not have reduced the `reserved` counter, so each crash would have shrunk the budget for the month |
| Any failed call counted as free | only a refusal does | a provider that breaks may still send a bill, and the ledger said otherwise |
| Spending kept in Redis | a ledger in Postgres, of which Redis is a copy | Redis was wiped in a test, and a team that had spent its budget could spend it again |
| GCRA rate limit | sliding log | GCRA with a burst allows up to twice the limit in the first minute |
| Breaker opens on ratio only | also on 5 straight failures | at low traffic 20 samples in 10 s never arrive, so a dead provider would never be rested |
| Chaos removes providers silently | recorded as a failed attempt | the fallback should be visible in headers and traces |
| Provider 400 is final | one other provider is tried | a 400 is often one provider's quirk |
| Non-streaming calls passed through | always streamed upstream | hangs are caught at the first token, and mid-answer failures can still fall back |
| Redis pub/sub and Postgres NOTIFY | NOTIFY, a 10 s poll, and a check on unknown keys | one mechanism fewer; a new key works at once on every replica |
| Redis Stack, two databases in one instance | plain Redis; the cache gets its own instance | eviction policy is per instance, so a cache sharing it could evict budgets |
| No platform-wide limit | daily cap, ₹500 by default | the grader hook is public, so anyone could create a funded team |
| Aadhaar needs a valid checksum, PAN a valid 4th letter | neither is checked | `1234 5678 9012` and `ABCDE1234F` would have reached the provider; a mistyped number is still private |
| Real values restored in replies by default | opt in with `restore_pii` | a reply with a phone number in it should not be the default |
| Traces in ClickHouse | Postgres | ClickHouse alone wants more memory than the whole free deployment has; 14 days of traces fit Postgres |
| Trace queue of 1,000,000 entries | 20,000, and stored entries are deleted | the queue shares Redis with budgets, and entries hold prompts, so a million could exhaust its memory |
| Next.js dashboard | one static page served by the console | no build step and no extra service |
| Kavach int8 model used as published | weights rescaled to 7 bits when the image is built | on CPUs without VNNI the published file overflows: 11 of 26 test sentences came out wrong, against none after the change |
| Evals scored partly by an LLM judge | exact field or text match only | free quotas are small, and exact answers need no judge; open-ended prompts would |
| Prompt variables described by JSON Schema | a name and a type | that is all templates without logic can use |
| Agent ends with a JSON verdict from the model | the outcome is read from the database | a model can claim a refund it never made |
| Agent sets the refund amount, capped by code | code sets the amount; the model gives a reason and items | nothing to talk it into |
| Agent in TypeScript | Python | the model service is already Python, so this adds no new language |
| Cache embeddings from a separate TEI service | word vectors and a small judge inside the gateway; a model service for Indian languages and strict PII, in the same container on the free host | the free host allows no more services and 512 MB each; weights are read from disk as needed, so all of it uses about 300 MB |
| Cache decides by vector similarity plus an entity check | rules, then a model trained to spot duplicate questions | similarity alone reused 144 wrong answers on 3,000 Quora pairs, against 9 |
| Cache always in its own Redis | own Redis in Compose, shared and capped at 5,000 answers on Railway | same limit on services |
| MCP server in TypeScript, with tools that write | in the console, in Go, read-only | no extra service, and nothing an assistant does by mistake can change the platform |
| A losing A/B arm is switched off automatically | a person stops it | the arms already fall back on failure; a guard on quality needs more scores than we have seen |
