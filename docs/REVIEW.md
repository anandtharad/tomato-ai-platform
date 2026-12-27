# What a review of the code found

In December 2026 a second AI assistant reviewed this repository and listed leads to verify. Each was checked against the code, and reproduced where that was practical. "True" means the behaviour was there, not always that it was a fault.

| Lead | About | Verdict | Now |
|---|---|---|---|
| SEC-01 | Platform password as the assistant's token | True | Fixed: keys of their own, read-only, limited in time, cancelled alone |
| SEC-02 | Public team-creation hook | True, and the graders need it | Reduced: a limit per address and per day; off by default |
| SEC-03 | Demo reset clears refunds | True | Fixed: a separate, signed-in action for the 8 examples, and the ledger keeps the history |
| SEC-04 | One team can take all capacity; bad keys cause database reads | True | Fixed: half the places at most, 20 reads a second at most |
| SEC-05 | Isolation between teams | Holds | More tests: races on new names, keys, scopes |
| FIN-01 | One request may run past the cap | True, on purpose | Kept and documented; otherwise the last rupee could never be spent |
| FIN-02 | The daily cap ignores running requests | True: 50 of 50 got in against a cap for 2 | Fixed: 10 of 100 against a cap for 10 |
| FIN-03 | A repeated settlement charges twice | True, through one lost reply | Fixed: tested with a connection that drops replies |
| FIN-04 | A failed settlement is only logged | True | Fixed: retried until recorded; holds of a dead gateway are charged |
| FIN-05 | Holds are too small | True | Fixed when the caller sets a limit; otherwise 512 tokens are assumed, as documented |
| FIN-06 | Failed attempts missing from the cost metric | True | Fixed: one bill feeds budget, record and metric |
| FIN-07 | Costs are calculated, not invoiced | True | Documented; importing invoices is not built |
| FIN-08 | Expired holds linger until the next request | True | Fixed: reading the figures closes them |
| PRIV-01 | Fields the check does not read | Partly: names and keys were covered, tool descriptions and schemas were not | Fixed for every field that leaves |
| PRIV-02 | Strict mode skips the reply | True | Fixed for what is stored and cached. The caller still gets the reply as written |
| PRIV-03 | The privacy check queues without limit | True: 6.4 s for a tiny check after a burst | Fixed: a short queue, then a clear refusal |
| PRIV-04 | Two countries' numbers become one | True | Fixed |
| PRIV-05 | Mistyped cards | True | Fixed when grouped like a card or named as one |
| PRIV-06 | Corrections sent back unchecked | True | Fixed |
| PRIV-07 | Short Hindi names in the cache | Not reproduced in 11 swaps, but only similarity stopped them | Rule now covers every length |
| PROMPT-01 | Ownership checked outside the write | True | Fixed: checked under the same lock |
| PROMPT-02 | Promotion on stale evidence | True | Fixed likewise |
| PROMPT-03 | No author, no record of hand-overs | True | Fixed |
| ROUTE-01, API-01 | Unknown model names are routed | True, and the brief requires it | Kept; `fallback: false` insists on a model |
| ROUTE-02 | One model needs another OpenAI API for tools | Not checked: it needs a paid key | Open |
| ROUTE-03 | Retry-After ignored | True | Fixed |
| ROUTE-04, 07 | Cost before the first word lost | True | Fixed |
| ROUTE-05 | Interleaved tool calls | No realistic case found | Unchanged |
| ROUTE-06 | An old address for Together | Not checked: it needs a key | Open |
| EVAL-01 | Loose marking | True: "not approved" matched "approved" | Fixed |
| EVAL-02, 06 | Held-out, reviewed datasets | True | Open: it takes people and more model calls than free quotas allow |
| EVAL-03 | Comparison with a baseline | Was there: the live version, same cases | Unchanged |
| EVAL-04 | "Chance it is better" is not that | True | Fixed: reworded, 20 cases at least, stricter when several are tried |
| EVAL-05 | Equal but uncertain passes if cheaper | True | Fixed: may cost 5 points of accuracy at worst |
| EVAL-07 | Answers that depend on time | True | Fixed: kept for a minute at most |
| EVAL-08 | Quality scores are static | True | Fixed for prompts in the registry: evals decide which model is tried first |
| EVAL-09, 10 | Reports and tests of the marking | Partly | Dataset revision and marking rules are recorded; more tests |
| EXP-01 | Two experiments started at once | True | Fixed in the database |
| EXP-02 | Callers can choose their arm | True, harmless: callers are our own teams | Unchanged |
| EXP-03 | Shadow limit is per gateway | True | Unchanged: their budget is shared, which is what costs money |
| EXP-04 | Two eval workers on one run | Possible | Fixed: a worker that lost its claim cannot write |
| EXP-05 | Result keys could collide | No real case | Changed to a proper key anyway |
| OBS-01 | Records can be lost | True, by design | Reduced: they wait out a Redis outage; money does not depend on them |
| OBS-02 | Refused requests not recorded | True for some | Fixed, except requests with no valid key |
| OBS-03 | Tools and settings not in the record | True | Fixed |
| OBS-05 | Readiness reports configuration | True | Fixed: it asks |
| OBS-04, 06 | Goals, alerts, runbook | Missing | Added |
| AGENT-01 | Records in memory | True | Fixed with `DATABASE_URL` |
| AGENT-02 | Credit and refund on one order; limits in a race | True: ₹99 and then ₹68 | Fixed: one transaction |
| AGENT-03 | The model decides money | Partly: code set the amount, but trusted the model on whether a complaint was about safety | Fixed: code spots illness and foreign objects itself, gives no money, and always calls a person |
| AGENT-04 | Simulated refunds | True | Said on the page |
| AGENT-05 | Tickets go nowhere | True | A list to work through, and an optional chat message |
| AGENT-06 | A new team at every restart | True | Limited by the hook; set `TOMATO_API_KEY` to avoid it |
| AGENT-07 | Signing out does not end a copied session | True | Fixed |
| API-02 | Rate checked late | True | Fixed: refused before the request is read |
| API-03 | Rate is per key | True, and says so | Unchanged |
| API-04 | A new key can be lost after it is saved | True | Fixed |
| API-05 | Limits on output | See FIN-05 |  |
| CACHE-01, 02, 04 | Cache boundaries and measurements | Boundaries hold | Ranges and limits published |
| CACHE-03 | Reasons for not caching are hidden | True | Fixed: a header and a metric |
| OPS-01 | The deployed container is not tested | True | Fixed: crash, outage, stop and restore on every change |
| OPS-02 | Backups | Missing | Scripts and a drill; no schedule |
| OPS-03 | Dependency checks | Missing, and 3 weaknesses were in use | Fixed: upgraded, and checked on every change. A licence is the owner's choice |
| OPS-04, 05 | Releases and settings | Partly | Runbook; the gateway already refuses a weak pepper or password |

The review missed three things we found on the way: known weaknesses in the database driver, a text library and the agent's web framework; example orders that grew too old to refund once the demo had run for a few hours; and a privacy service that counted the host's processors as its own.

Still open and worth doing: held-out evals reviewed by people, invoices from providers, company sign-in, scheduled backups, and an outside security test.
