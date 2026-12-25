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
