# The spending ledger

**Problem.** Budgets lived only in Redis. On 2026-12-27 a team that had used up its budget was refused; Redis was wiped; its spend read ₹0 and it could spend again. Traces in Postgres knew the cost, but they are kept 14 days, can be dropped when the queue is full, and are written after the fact. They are a record for people, not an account.

**The rule.** Every call to a provider that may cost money has exactly one row in Postgres, and the row is there *before* the call is made. Whatever crashes afterwards, the call is known.

## What each store is for

| Store | Holds | If it is lost |
|---|---|---|
| Postgres, table `ledger` | the account: one row for each call to a provider | restore a backup; no spending is allowed without it |
| Redis, `bud:` and `day:` | a fast copy, so that many requests at once cannot pass a budget together | rebuilt from the ledger, team by team, before the next request of that team is let in |
| Postgres, `traces` | what happened, for people | nothing about money changes |

## Life of a row

```mermaid
stateDiagram-v2
  [*] --> open: written before the call, with the most it may cost
  open --> settled: the provider said what it used
  open --> estimated: it answered but did not say, so we count the text
  open --> released: it was never reached, or it refused
  open --> unresolved: it broke or went silent, or the gateway died
  unresolved --> settled: the answer turned up late
  unresolved --> released: a person found out it was not billed
```

`settled`, `estimated` and `released` are final. A trigger in the database refuses any other step, any change to what was written at the start, and any deletion of a row younger than 13 months. So a second settlement of the same call changes nothing, whoever sends it.

Each row has the most the call could cost (`held_micro`) and what the team was charged (`charged_micro`). For an unresolved call the two may differ, and that is shown, not hidden:

| Unresolved because | The team is charged | Why |
|---|---|---|
| the gateway died during the call | the held amount | it may well have been answered and billed |
| the provider timed out, dropped the connection or answered with a 5xx before a word arrived | nothing | an outage must not use up budgets; what it may have cost is listed at `/dashboard/api/ledger` |

**What counts as a refusal.** A 4xx says no before any work is done, so the row is `released`. So is a call that never got a connection. A 5xx or a 408 is not a refusal: the provider broke, and nobody knows how far it had got. Nor is an error inside a stream that had begun, whatever number it names, nor a model whose JSON the provider threw away.

**A count that cannot be true** (negative, larger than any model can read or write, or not a number) is not believed. The text is counted instead, and the row is `estimated`.

**Three figures, not one.** `GET /v1/usage` and the team's page split what was spent into what providers reported, what we counted, and what is charged without knowing, with the most the unknown calls can have cost.

**No design can recover an exact amount the provider never told us.** An unresolved row says so, until a person or a late answer settles it.

## One request

1. **Admit** in Redis, as before: rate, then the likely cost is held against the month and the day.
2. A cached answer ends here. It costs nothing, and its tokens are noted afterwards.
3. **Open a row** for the call, and wait until Postgres has it. Rows that arrive together share one commit.
4. Call the provider. A fallback, a retry and a JSON correction are calls of their own, with rows of their own.
5. **Close the row** and settle in Redis, after the caller has the last byte. Both are repeated until they succeed, and both are harmless to repeat. Giving back the hold of a refused request is repeated in the same way.

The row names the month and the day that *admitted* the request, whatever the clock says when the call is made.

## When something is away

| Lost | What happens |
|---|---|
| Redis | 503 for teams with a hard budget, as before |
| Redis comes back empty | the first request of each team finds no balance, reads it from the ledger, and only then is admitted. Calls still running get their holds back |
| Redis comes back with an old copy | the balance is there but too low. The regular check finds it within two minutes and corrects it |
| Postgres | teams with a hard budget get a 503 (`ledger_unavailable`) for anything that needs a provider; cached answers still work. Teams without one go on, and their rows wait in memory until it returns; past 50,000 waiting rows they are refused too, as the next step would be losing them all |
| A gateway, mid-call | its open rows are found after ten minutes and become `unresolved`, charged at the held amount |

**This is a change.** Until now requests went on while Postgres was down. For a team with a hard limit that would mean spending nobody could prove later, so it now stops. Going on with Redis alone would need its own guarantees first: how it saves to disk, how much each team may spend unrecorded, for how long, and how that is brought back into the ledger. None of that is built.

## The regular check

Every minute the console compares the two balances of each team that was active, and of the platform's day. Holds that have expired are closed first. Redis is corrected only when nothing of that team is running in either store, neither money nor tokens, the same difference was seen twice in a row, and the balance has not moved since it was read. A difference raises an alert either way.

A team counts as active if a row of it was opened *or closed* in the last quarter of an hour. Every tenth check, and the first one after a start, looks at every team of the month: one that Redis wrongly takes for used up makes no calls, so nothing about it would ever move.

Two consoles may check at once. The correction is made only if the balance is still what was read, so one of them wins and the other changes nothing.

## Moving over

Teams have balances in Redis from before there was a ledger. The first time a gateway meets one, it writes the difference to the ledger as an `opening` row, so nobody's month starts again at zero.

**Going back:** set `LEDGER=off` and restart. Budgets then work from Redis alone, as before. The table stays, and is caught up by an opening row when the ledger is switched on again.

## What else was considered

| Choice | Why not |
|---|---|
| Write the charge to Postgres after the call | if the gateway dies in between, a call was billed and nobody knows |
| A line in Redis with each charge, copied to Postgres later | loses what was not copied when Redis goes |
| Admit in Postgres and drop the Redis copy | every request would wait on one row for its team; under load they queue behind each other |
| A log file on the gateway's disk | the free host throws the disk away on restart |
| Redis saved to disk on every write | slower than one shared commit in Postgres, and still one copy |
