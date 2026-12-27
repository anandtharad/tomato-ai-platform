# Deploy on Railway

New accounts get a trial: 30 days or $5 of use, whichever ends first. After it Railway stops the services, and its Free plan has room for 3, while this needs 4 (gateway, agent, Postgres, Redis). To stay up longer, move to the Hobby plan before the trial ends. Check the current terms on [Railway's pricing page](https://railway.com/pricing). The workflow `live` looks at the site every 3 hours, and GitHub emails you if it does not answer.

1. Sign in at [railway.com](https://railway.com) with the GitHub account that owns this repository.
2. **New Project → Deploy from GitHub repo →** `tomato-ai-platform`.
3. In the project, add **Database → PostgreSQL**, then **Database → Redis**.
4. Open the `tomato-ai-platform` service. Set **Settings → Root Directory** to `services/gateway` and **Settings → Config-as-code** to `/services/gateway/railway.json`: Railway does not look for that file in the root directory by itself. In **Variables → Raw Editor**, paste this and fill in the blanks. `KEY_PEPPER` is any random string of 32 or more characters; changing it later invalidates every issued key. `CONSOLE_PASSWORD` protects the dashboard and needs 12 or more characters.

   ```
   DATABASE_URL=${{Postgres.DATABASE_URL}}
   REDIS_URL=${{Redis.REDIS_URL}}
   KEY_PEPPER=
   GROQ_API_KEY=
   GOOGLE_API_KEY=
   OPENROUTER_API_KEY=
   CONSOLE_PASSWORD=
   EVAL_HOOKS_ENABLED=true
   CHAOS_ENABLED=true
   GLOBAL_DAILY_CAP_INR=500
   ```
5. **Settings → Networking → Generate Domain.**
6. Check it: `curl https://<domain>/readyz` should list your providers with `"upstream":"live"`. The dashboard is at `https://<domain>/dashboard/`; sign in as `admin` with `CONSOLE_PASSWORD`, then add people.

With `CONSOLE_PASSWORD` set, the gateway also runs trace storage, evals and the dashboard, which saves a service. To run them separately, deploy the repository again with the start command `/console`, the same `DATABASE_URL`, `REDIS_URL` and `KEY_PEPPER`, the password, and `GATEWAY_URL` pointing at the gateway.

## The refund agent

1. In the same project, **New → GitHub Repo → `tomato-ai-platform`** again. Rename the new service `agent`.
2. In `agent`: **Settings → Root Directory** → `services/agent`, and **Settings → Config-as-code** → `/services/agent/railway.json`.
3. Add these variables, with your gateway's domain:

   ```
   GATEWAY_URL=https://<gateway domain>
   AGENT_PASSWORD=
   ```

   To keep its records through restarts, also add `DATABASE_URL=${{Postgres.DATABASE_URL}}`. With `AGENT_MODE=production` it does not start without that, has no example orders, no restarts and no judge's password, and reports itself unhealthy while the database is away. It records refunds; paying them out needs a payment provider, which is not built. It uses tables of its own there. That works only if the agent is in the same Railway project as Postgres. From another project, use the value of Postgres's `DATABASE_PUBLIC_URL`, which needs public access switched on and so puts the database's door on the internet; the agent insists on encryption then. If the address cannot be used, the agent starts with its records in memory and says so on its page. `AGENT_PASSWORD` needs 12 or more characters; using the dashboard's password keeps things simple. With `EVAL_HOOKS_ENABLED` on at the gateway, the agent creates its own team with a ₹50 budget. Otherwise give it a key in `TOMATO_API_KEY`.
4. **Settings → Networking → Generate Domain.** Each run makes 2 to 5 model calls.
5. On the gateway, add `AGENT_URL=https://<agent domain>`. The start page at the gateway's bare address and the dashboard's menu then lead to the agent.

## The platform's own models

Nothing to set up. The gateway's image holds three small models: one for the cache in English, one for the cache in Indian languages, and one that finds names and addresses for strict PII mode. `/readyz` shows them as `"cache":"semantic"`, `"cache_indian":true` and `"pii_model":true`. Everything together uses about 300 MB. The image takes several minutes to build, and about 2.7 GB of memory while it does.

- To use less memory, set `MODELS_COMMAND` to `off`: strict requests are then refused, and Indian languages are matched word for word. Set `CACHE_MODELS_DIR` to `none` to do the same for English.
- To give the models a machine of their own, build the Dockerfile's `models` stage there and set `MODELS_URL` on the gateway to its private address. Nothing else changes; this is how Docker Compose runs them.
- The cache shares the budgets' Redis unless `CACHE_REDIS_URL` is set.

## Optional

- `ALERT_WEBHOOK` on the gateway posts new alerts to a chat; `TICKET_WEBHOOK` on the agent does the same for cases that need a person. Slack, Mattermost and Google Chat webhooks work.
- `DEMO_PASSWORD` on the gateway and the agent opens a read-only account, `judge`. It is meant to be published, so use a password you use nowhere else.
- To connect Claude or another assistant, make a key under **Assistants** in the dashboard.
- `AUTO_EVAL_CALLS_PER_DAY` on the gateway limits the evals that new prompt versions start by themselves; 0 turns them off.
- Backups are not automatic. See [RUNBOOK.md](RUNBOOK.md#backups).

An update starts the new copy beside the old one, which gets 30 seconds to finish what it is doing (`overlapSeconds` and `drainingSeconds` in each `railway.json`). Railway's own default is none, so without the Config-as-code path the site is away for a second or two.

Do not set `MOCK_LLM_URL`: it replaces real models with a simulator.

**Free provider quotas are small.** On 2026-12-25 Groq's free tier reported 100 requests per model per day, and OpenRouter documents 50 a day in total. When a quota runs out the gateway moves to the next model, but a long test run can exhaust them all.
