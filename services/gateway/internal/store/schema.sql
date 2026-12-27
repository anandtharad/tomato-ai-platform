CREATE TABLE IF NOT EXISTS teams (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  slug           text NOT NULL UNIQUE,
  policy         text NOT NULL DEFAULT 'cheapest' CHECK (policy IN ('cheapest','fastest','best')),
  budget_micro   bigint NOT NULL DEFAULT -1,  -- millionths of a rupee per month, -1 = none
  token_budget   bigint NOT NULL DEFAULT -1,  -- tokens per month, -1 = none
  hard_stop      boolean NOT NULL DEFAULT true,
  blocked_topics text[] NOT NULL DEFAULT '{}',
  created_at     timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE teams ADD COLUMN IF NOT EXISTS pii_strict boolean NOT NULL DEFAULT false;
ALTER TABLE teams ADD COLUMN IF NOT EXISTS cache_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE teams ADD COLUMN IF NOT EXISTS cache_threshold real NOT NULL DEFAULT 0.9;  -- how sure the model must be that two questions are the same
ALTER TABLE teams ADD COLUMN IF NOT EXISTS cache_ttl_seconds integer NOT NULL DEFAULT 3600;
CREATE TABLE IF NOT EXISTS api_keys (
  key_id      text PRIMARY KEY,
  team_id     uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  secret_hmac bytea NOT NULL,
  rpm         integer NOT NULL DEFAULT 60 CHECK (rpm > 0),
  disabled_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS config_version (
  only_row boolean PRIMARY KEY DEFAULT true CHECK (only_row),
  version  bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS team_changes (
  id         bigserial PRIMARY KEY,
  team_id    uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  change     text NOT NULL,
  changed_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE team_changes ADD COLUMN IF NOT EXISTS who text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS team_changes_team ON team_changes (team_id, id DESC);
INSERT INTO config_version (version) VALUES (1) ON CONFLICT DO NOTHING;

-- Any change to teams or keys, from any writer, tells every gateway to reload.
CREATE OR REPLACE FUNCTION bump_config() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE config_version SET version = version + 1;
  PERFORM pg_notify('tomato_config', '');
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER teams_bump AFTER INSERT OR UPDATE OR DELETE ON teams
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();
CREATE OR REPLACE TRIGGER api_keys_bump AFTER INSERT OR UPDATE OR DELETE ON api_keys
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();

-- Try a model on real traffic. shadow: it also answers, and only we see the
-- reply. ab: a share of callers get its reply instead of the usual one.
CREATE TABLE IF NOT EXISTS experiments (
  name       text PRIMARY KEY,
  kind       text NOT NULL CHECK (kind IN ('shadow','ab')),
  team_id    uuid REFERENCES teams(id) ON DELETE CASCADE,  -- null for every team
  model      text NOT NULL,
  percent    integer NOT NULL CHECK (percent BETWEEN 1 AND 100),
  started_at timestamptz NOT NULL DEFAULT now(),
  stopped_at timestamptz
);
-- The smallest difference in quality worth knowing about. It is chosen when the test
-- starts, because choosing it after seeing the results would prove anything.
ALTER TABLE experiments ADD COLUMN IF NOT EXISTS matters real NOT NULL DEFAULT 0.05 CHECK (matters BETWEEN 0.01 AND 0.5);
-- One of a kind at a time for a team, or for all teams. Should two be running from
-- before this rule, the newer one stays.
UPDATE experiments e SET stopped_at = now() WHERE stopped_at IS NULL AND EXISTS (SELECT 1 FROM experiments n
  WHERE n.stopped_at IS NULL AND n.kind = e.kind AND n.team_id IS NOT DISTINCT FROM e.team_id AND (n.started_at, n.name) > (e.started_at, e.name));
CREATE UNIQUE INDEX IF NOT EXISTS experiments_running ON experiments (kind, coalesce(team_id, '00000000-0000-0000-0000-000000000000')) WHERE stopped_at IS NULL;
CREATE OR REPLACE TRIGGER experiments_bump AFTER INSERT OR UPDATE OR DELETE ON experiments
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();
CREATE TABLE IF NOT EXISTS feedback (
  request_id text PRIMARY KEY,
  team_id    text NOT NULL,
  score      real NOT NULL CHECK (score BETWEEN 0 AND 1),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS prompt_versions (
  slug       text NOT NULL,
  version    integer NOT NULL,
  body       jsonb NOT NULL,
  note       text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (slug, version)
);
CREATE TABLE IF NOT EXISTS prompt_labels (
  slug     text NOT NULL,
  label    text NOT NULL,
  version  integer NOT NULL,
  moved_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (slug, label),
  FOREIGN KEY (slug, version) REFERENCES prompt_versions (slug, version)
);
-- A prompt listed here belongs to one team, and to others does not exist. The rest
-- are shared.
CREATE TABLE IF NOT EXISTS prompt_owners (
  slug    text PRIMARY KEY,
  team_id uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE
);
CREATE OR REPLACE TRIGGER prompt_owners_bump AFTER INSERT OR UPDATE OR DELETE ON prompt_owners
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();
ALTER TABLE prompt_versions ADD COLUMN IF NOT EXISTS who text NOT NULL DEFAULT '';
-- Who gave a prompt to whom. Rows are only ever added.
CREATE TABLE IF NOT EXISTS prompt_handovers (
  id      bigserial PRIMARY KEY,
  slug    text NOT NULL,
  from_team text NOT NULL,  -- empty for every team
  to_team   text NOT NULL,
  who     text NOT NULL,
  at      timestamptz NOT NULL DEFAULT now()
);
-- How well each model does each prompt version, from its latest eval. Routing uses it;
-- see route.Plan.
CREATE TABLE IF NOT EXISTS prompt_scores (
  slug        text NOT NULL,
  version     integer NOT NULL,
  model       text NOT NULL,
  cases       integer NOT NULL,       -- answered
  correct     integer NOT NULL,
  bad_json    integer NOT NULL,       -- answered, but never in the form asked for
  no_answer   integer NOT NULL,       -- failed or refused, so not among the cases
  p50_ms      integer NOT NULL,
  p95_ms      integer NOT NULL,
  cost_micro  bigint NOT NULL,        -- of all the cases together
  dataset     text NOT NULL,
  revision    integer NOT NULL,
  run_id      uuid,
  measured_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (slug, version, model)
);
CREATE OR REPLACE TRIGGER prompt_scores_bump AFTER INSERT OR UPDATE OR DELETE ON prompt_scores
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();
-- The cases each new version of a prompt is tested on by itself.
CREATE TABLE IF NOT EXISTS prompt_tests (
  slug    text PRIMARY KEY,
  dataset text NOT NULL
);
CREATE TABLE IF NOT EXISTS prompt_moves (
  id           bigserial PRIMARY KEY,
  slug         text NOT NULL,
  label        text NOT NULL,
  from_version integer,
  to_version   integer NOT NULL,
  reason       text NOT NULL,
  run_id       uuid,
  forced       boolean NOT NULL DEFAULT false,
  moved_at     timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE prompt_moves ADD COLUMN IF NOT EXISTS who text NOT NULL DEFAULT '';
-- "What was version 2?" must always have the same answer.
CREATE OR REPLACE FUNCTION refuse_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'prompt versions cannot be changed; add a new version'; END $$;
CREATE OR REPLACE TRIGGER prompt_versions_fixed BEFORE UPDATE OR DELETE ON prompt_versions
  FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE OR REPLACE TRIGGER prompt_versions_bump AFTER INSERT ON prompt_versions
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();
CREATE OR REPLACE TRIGGER prompt_labels_bump AFTER INSERT OR UPDATE OR DELETE ON prompt_labels
  FOR EACH STATEMENT EXECUTE FUNCTION bump_config();

-- The account of what was spent: one row for each call to a provider, written before the
-- call is made. Budgets in Redis are a fast copy of it. See docs/design/ledger.md.
CREATE TABLE IF NOT EXISTS ledger (
  id            text PRIMARY KEY,  -- the request, and which of its calls
  request_id    text NOT NULL,
  team_id       text NOT NULL,     -- text: shadow traffic has a name for one, and a deleted team's spending stays
  period        text NOT NULL,     -- the month whose budget pays, in India: 2026-12
  day           text NOT NULL,     -- the day whose cap pays; empty for a balance brought in
  kind          text NOT NULL CHECK (kind IN ('call','cached','opening')),
  provider      text NOT NULL,
  model         text NOT NULL,
  state         text NOT NULL CHECK (state IN ('open','settled','estimated','released','unresolved')),
  held_micro    bigint NOT NULL CHECK (held_micro >= 0),     -- the most it may cost, in millionths of a rupee
  held_tokens   bigint NOT NULL CHECK (held_tokens >= 0),
  charged_micro bigint NOT NULL DEFAULT 0 CHECK (charged_micro >= 0),
  tokens        bigint NOT NULL DEFAULT 0 CHECK (tokens >= 0),
  opened_at     timestamptz NOT NULL DEFAULT now(),
  closed_at     timestamptz,
  why           text NOT NULL DEFAULT ''  -- for people: what is known about an unresolved call
);
CREATE INDEX IF NOT EXISTS ledger_month ON ledger (period, team_id, state) INCLUDE (charged_micro, held_micro, tokens);
CREATE INDEX IF NOT EXISTS ledger_day ON ledger (day) INCLUDE (charged_micro, tokens);
CREATE INDEX IF NOT EXISTS ledger_unsure ON ledger (opened_at) WHERE state IN ('open','unresolved');
CREATE INDEX IF NOT EXISTS ledger_request ON ledger (request_id);
-- Rows are added in order of time, so these few pages are enough to find the latest.
CREATE INDEX IF NOT EXISTS ledger_opened ON ledger USING brin (opened_at) WITH (pages_per_range = 32);
CREATE INDEX IF NOT EXISTS ledger_closed ON ledger USING brin (closed_at) WITH (pages_per_range = 32, autosummarize = on);

-- An account that can be edited proves nothing. A row may only be closed, once; one that
-- is unresolved may still be cleared up. What was written first never changes.
CREATE OR REPLACE FUNCTION guard_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    IF OLD.opened_at > now() - interval '13 months' THEN
      RAISE EXCEPTION 'the ledger is kept for 13 months';
    END IF;
    RETURN OLD;
  END IF;
  IF (NEW.id, NEW.request_id, NEW.team_id, NEW.period, NEW.day, NEW.kind, NEW.provider, NEW.model, NEW.held_micro, NEW.held_tokens, NEW.opened_at)
     IS DISTINCT FROM (OLD.id, OLD.request_id, OLD.team_id, OLD.period, OLD.day, OLD.kind, OLD.provider, OLD.model, OLD.held_micro, OLD.held_tokens, OLD.opened_at) THEN
    RAISE EXCEPTION 'what was written to the ledger first cannot be changed';
  END IF;
  IF OLD.state IN ('settled','estimated','released') OR NEW.state = 'open' OR (OLD.state = 'unresolved' AND NEW.state = 'unresolved') THEN
    RAISE EXCEPTION 'a ledger row cannot go from % to %', OLD.state, NEW.state;
  END IF;
  RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER ledger_guard BEFORE UPDATE OR DELETE ON ledger
  FOR EACH ROW EXECUTE FUNCTION guard_ledger();
