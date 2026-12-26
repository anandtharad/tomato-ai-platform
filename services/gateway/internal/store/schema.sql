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
