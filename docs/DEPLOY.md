# Deploy on Railway

New accounts get a 30-day trial with $5 of credit and no sleeping. After it, the Free plan sleeps idle services.

1. Sign in at [railway.com](https://railway.com) with the GitHub account that owns this repository.
2. **New Project → Deploy from GitHub repo →** `tomato-ai-platform`.
3. In the project, add **Database → PostgreSQL**, then **Database → Redis**.
4. Open the `tomato-ai-platform` service. Set **Settings → Root Directory** to `services/gateway`. In **Variables → Raw Editor**, paste this and fill in the blanks. `KEY_PEPPER` is any random string of 32 or more characters; changing it later invalidates every issued key. `CONSOLE_PASSWORD` protects the dashboard and needs 12 or more characters.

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
2. In `agent`: **Settings → Root Directory** → `services/agent`.
3. Add these variables, with your gateway's domain:

   ```
   GATEWAY_URL=https://<gateway domain>
   AGENT_PASSWORD=
   ```

   `AGENT_PASSWORD` needs 12 or more characters; using the dashboard's password keeps things simple. With `EVAL_HOOKS_ENABLED` on at the gateway, the agent creates its own team with a ₹50 budget. Otherwise give it a key in `TOMATO_API_KEY`.
4. **Settings → Networking → Generate Domain.** Each run makes 2 to 4 model calls.

## The semantic cache

Nothing to set up: the models are inside the image. `/readyz` shows `"cache":"semantic"` when they loaded and `"exact"` when they did not. The gateway needs about 300 MB; if the host stops it for using too much memory, set `CACHE_MODELS_DIR` to `none`, and the cache matches word for word only. It shares the budgets' Redis unless `CACHE_REDIS_URL` is set.

## Optional: strict PII mode

Needs about 400 MB of memory, so it fits the trial's 1 GB per service but is tight on the Free plan's 0.5 GB.

1. In the same project, **New → GitHub Repo → `tomato-ai-platform`** again. Rename the new service `guard`.
2. In `guard`: **Settings → Root Directory** → `services/guard`, and add the variable `PORT=8082`. Do not generate a domain for it.
3. In the gateway service add `GUARD_URL=http://guard.railway.internal:8082`.
4. `/readyz` should now show `"pii_model":true`.

Do not set `MOCK_LLM_URL`: it replaces real models with a simulator.

**Free provider quotas are small.** On 2026-12-25 Groq's free tier reported 100 requests per model per day, and OpenRouter documents 50 a day in total. When a quota runs out the gateway moves to the next model, but a long test run can exhaust them all.
