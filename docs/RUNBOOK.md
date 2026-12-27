# Runbook

## What we hold ourselves to

Checked every 30 seconds over the last 10 minutes, once there are 50 requests to judge by.

| Goal | Alert when |
|---|---|
| 99% of requests that were not refused are answered | more than 1% fail |
| 19 in 20 requests get under 50 ms of delay from us | it is over 50 ms |
| Every rupee is recorded | any cost is waiting to be recorded |
| Records are stored within 2 minutes | the oldest has waited longer, or 10,000 are waiting |

These are goals, not promises to customers: the platform has no uptime history to base one on.

Alerts are at the top of the dashboard's overview. With `ALERT_WEBHOOK` set, each new one is also posted to a chat, again after 6 hours if it is still there. They are in the logs as `"msg":"alert"`, and in the assistant's `platform_health` tool. Prometheus metrics are on port 9090.

## When an alert appears

| Alert | What it means | Do this |
|---|---|---|
| No gateway is reporting | gateways are down, or Redis is | open `/readyz`. If it answers with Redis down, restart Redis. If it does not answer, read the gateway's log and redeploy the last good version |
| The model service is not answering | strict requests are refused; Hindi questions are matched word for word | it restarts itself in seconds. If it keeps stopping, look for `the model service stopped` in the log; memory is the usual cause. `MODELS_COMMAND=off` runs without it |
| A gateway cannot reach the database | teams with a hard budget are refused with `ledger_unavailable`, because their spending could not be recorded; cached answers go on, and so do teams without one | check Postgres. Nothing needs doing on the gateway once it is back |
| Costs are waiting to be recorded | Redis is not taking writes | check that Redis is up and not full. Gateways retry until it is. If one is stopped first, its holds are charged at the estimate after 5 minutes |
| Budgets had lost track of spending, and were corrected | Redis was restored from an old copy, or lost some of its data | nothing: the ledger is right. If it keeps happening, find out why Redis loses data |
| Budgets do not match the spending ledger | they differ, and could not be corrected yet, usually because the team is busy | look again in a few minutes. If it stays, compare `GET /v1/usage` with `SELECT sum(charged_micro) FROM ledger WHERE team_id = … AND period = …`; the ledger counts |
| A model is resting | it failed 5 times in a row, or half of 20 | normal during a provider outage; others answer. If all rest, check keys and quotas at the providers |
| Requests are failing | see "Failed tries" on the overview | usually quotas: add a key for another provider. Undo the last prompt or model change if it began then |
| We are adding more than 50 ms | too little processor | add a gateway, or lower `TEAM_MAX_INFLIGHT` if one team is the cause |
| Records are waiting | the console or Postgres is slow | check Postgres's disk. The oldest records are lost beyond 20,000. Budgets are not affected |
| A team has used 90% of its budget | it will be refused soon | tell them, or raise it under Teams |
| Eval runs have stopped moving | the worker died with nobody to take over | restart the console, which picks them up again |

## Urgent jobs

- **A team's key leaked.** Teams → the team → turn the key off. It stops within a second everywhere. Make a new one.
- **An assistant's key leaked.** Assistants → Cancel.
- **Somebody left.** People → Turn off. Their sessions end at once.
- **The platform password leaked.** Change `CONSOLE_PASSWORD` and restart, then sign everyone out: `DELETE FROM console_sessions`.
- **`KEY_PEPPER` leaked together with the database.** Change it. Every team's key stops working and must be made again.
- **Spending runs away.** Set `GLOBAL_DAILY_CAP_INR` lower and restart. `EVAL_HOOKS_ENABLED=false` closes the public way to make teams.
- **A bad prompt went live.** Prompts → the prompt → Roll back. It takes under a second.

## Deploying and going back

CI tests the same single container that Railway runs. To go back, redeploy the earlier build in Railway. Database changes only ever add tables and columns, so the previous version runs on the newer database. That is a rule for anyone changing `schema.sql`.

After a deploy, check that `/readyz` shows `"degraded":[]`, send one request, and look at the overview.

## Calls nobody can account for

`GET /dashboard/api/ledger` lists calls that are `unresolved`: the provider broke or went silent, or a gateway died during the call. After an outage there may be many; teams are not charged for those. Each shows what was charged and the most it can have cost. Compare them with the provider's own usage page. To clear one up:

```sql
UPDATE ledger SET state = 'settled', charged_micro = 1234, closed_at = now(), why = 'on the provider''s bill' WHERE id = 'req_…:1';
```

The database allows this once for each row. Redis follows within two minutes.

**To go back to budgets in Redis alone**, set `LEDGER=off` and restart. Nothing is deleted. When it is switched on again, what was spent meanwhile is brought in.

## Backups

Not automatic. Before anything risky, and on whatever schedule you can bear to lose:

```bash
DATABASE_URL=postgres://... BACKUP_PASSPHRASE=... scripts/backup.sh
DATABASE_URL=postgres://<empty database> BACKUP_PASSPHRASE=... scripts/restore.sh tomato-....dump.enc
```

CI restores a backup into an empty database on every change and sends a request with an old key. Keep `KEY_PEPPER` apart from the backup: without it no team's key works, and with it a stolen backup is worth more.

- **Lost if the database is lost:** everything since the last backup.
- **Redis is not backed up, and need not be.** It holds a copy of this month's spending, the cache and unsaved records. If it is lost, each team's spending is read back from the ledger with its next request.

Whole records are kept for 14 days, and the text of prompts and replies for 3. To forget a team, delete its row from `teams` (keys, prompts it owns and members go with it), and its rows from `traces`.
