CREATE TABLE IF NOT EXISTS traces (
  request_id        text PRIMARY KEY,
  ts                timestamptz NOT NULL,
  stored_at         timestamptz NOT NULL DEFAULT now(),
  team_id           text NOT NULL,
  team              text NOT NULL,
  key_id            text NOT NULL,
  conversation_id   text NOT NULL,
  policy            text NOT NULL,
  requested_model   text NOT NULL,
  provider          text NOT NULL,
  model             text NOT NULL,
  status            int NOT NULL,
  error_type        text NOT NULL,
  stream            boolean NOT NULL,
  tools             boolean NOT NULL,
  partial           boolean NOT NULL,
  prompt_tokens     int NOT NULL,
  completion_tokens int NOT NULL,
  cached_tokens     int NOT NULL,
  usage_estimated   boolean NOT NULL,
  cost_micro        bigint NOT NULL,
  latency_ms        bigint NOT NULL,
  ttft_ms           bigint NOT NULL,
  overhead_us       bigint NOT NULL,
  fallbacks         int NOT NULL,
  attempts          jsonb NOT NULL,
  breaker_skipped   text[] NOT NULL,
  chaos             text NOT NULL,
  config_version    bigint NOT NULL,
  pii               jsonb NOT NULL,
  schema_repaired   boolean NOT NULL,
  input             text NOT NULL,
  output            text NOT NULL
);
CREATE INDEX IF NOT EXISTS traces_ts ON traces (ts DESC);
CREATE INDEX IF NOT EXISTS traces_team_ts ON traces (team, ts DESC);
CREATE INDEX IF NOT EXISTS traces_conversation ON traces (conversation_id, ts) WHERE conversation_id <> '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS prompt text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS cache text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS cache_score real NOT NULL DEFAULT 0;
ALTER TABLE traces ADD COLUMN IF NOT EXISTS cache_question text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS saved_micro bigint NOT NULL DEFAULT 0;
ALTER TABLE traces ADD COLUMN IF NOT EXISTS experiment text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS arm text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS settings text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS ranked text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS caller text NOT NULL DEFAULT '';
ALTER TABLE traces ADD COLUMN IF NOT EXISTS why jsonb NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS traces_experiment ON traces (experiment, ts DESC) WHERE experiment <> '';

-- Running totals for the overview; see rollup.go.
CREATE TABLE IF NOT EXISTS rollups (
  res    integer NOT NULL,  -- seconds covered
  bucket bigint NOT NULL,   -- unix time it starts
  kind   text NOT NULL,
  name   text NOT NULL,
  data   json NOT NULL,
  PRIMARY KEY (res, bucket, kind, name)
) WITH (fillfactor = 50);

CREATE TABLE IF NOT EXISTS datasets (
  name       text PRIMARY KEY,
  items      jsonb NOT NULL,  -- [{"variables": {...}, "expected": {...} | "text"}]
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS eval_runs (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  slug        text NOT NULL,
  versions    integer[] NOT NULL,
  models      text[] NOT NULL,
  dataset     text NOT NULL,
  items       jsonb NOT NULL,  -- a copy, so later edits to the dataset cannot change a finished run
  status      text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','done','failed','cancelled')),
  error       text NOT NULL DEFAULT '',
  summary     jsonb,
  heartbeat   timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz
);
CREATE TABLE IF NOT EXISTS eval_results (
  run_id     uuid NOT NULL REFERENCES eval_runs(id) ON DELETE CASCADE,
  item       integer NOT NULL,
  version    integer NOT NULL,
  model      text NOT NULL,
  correct    boolean NOT NULL,
  score      real NOT NULL,
  output     text NOT NULL,
  error      text NOT NULL,
  latency_ms integer NOT NULL,
  cost_micro bigint NOT NULL,
  request_id text NOT NULL,
  PRIMARY KEY (run_id, item, version, model)
);

ALTER TABLE datasets ADD COLUMN IF NOT EXISTS revision integer NOT NULL DEFAULT 1;
ALTER TABLE eval_runs ADD COLUMN IF NOT EXISTS revision integer NOT NULL DEFAULT 1;
ALTER TABLE eval_runs ADD COLUMN IF NOT EXISTS scoring integer NOT NULL DEFAULT 1;  -- see scoringRules in evals.go
ALTER TABLE eval_runs ADD COLUMN IF NOT EXISTS lease uuid;  -- of the worker that holds the run now
ALTER TABLE eval_runs ADD COLUMN IF NOT EXISTS automatic boolean NOT NULL DEFAULT false;
ALTER TABLE eval_runs ADD COLUMN IF NOT EXISTS planned_calls integer NOT NULL DEFAULT 0;  -- of an automatic run, without the answers it reuses

-- People who sign in to the dashboard; see auth.go.
CREATE TABLE IF NOT EXISTS console_users (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email       text NOT NULL UNIQUE,
  name        text NOT NULL,
  role        text NOT NULL CHECK (role IN ('admin','builder','viewer','team')),
  team_id     uuid REFERENCES teams(id) ON DELETE CASCADE,
  password    text NOT NULL,
  must_change boolean NOT NULL DEFAULT true,
  disabled_at timestamptz,
  last_login  timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  CHECK ((role = 'team') = (team_id IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS console_sessions (
  id         bytea PRIMARY KEY,  -- a hash, so a copy of this table signs nobody in
  user_id    uuid REFERENCES console_users(id) ON DELETE CASCADE,  -- null for the platform password
  expires_at timestamptz NOT NULL
);

ALTER TABLE console_sessions ADD COLUMN IF NOT EXISTS demo boolean NOT NULL DEFAULT false;

-- Keys for assistants; see keys.go. They open the MCP server and nothing else.
CREATE TABLE IF NOT EXISTS assistant_keys (
  id         text PRIMARY KEY,
  hash       bytea NOT NULL,
  name       text NOT NULL,
  scope      text NOT NULL CHECK (scope IN ('all','numbers')),
  created_by text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  last_used  timestamptz,
  revoked_at timestamptz,
  revoked_by text NOT NULL DEFAULT ''
);
