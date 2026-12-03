-- Shared with ledger-api (internal/module/raw_transactions/schema.sql there). Safe on a database that already has these.
CREATE SCHEMA IF NOT EXISTS ledger;

CREATE TABLE IF NOT EXISTS ledger.users (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name            text NOT NULL UNIQUE,
    holder          text NOT NULL,          -- name as the bank prints it
    parse_hint      text NOT NULL DEFAULT '',
    auth_user_id    text UNIQUE,            -- neon_auth."user".id; never link by email, sign-ups are unverified
    ingest_key_hash bytea UNIQUE,           -- sha256 of the key the phone sends as X-API-Key
    created_at      timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE ledger.users ADD COLUMN IF NOT EXISTS api_key_hash bytea UNIQUE; -- sha256 of the key the web app sends

CREATE TABLE IF NOT EXISTS ledger.raw_transactions (
    id          text PRIMARY KEY,
    user_id     bigint NOT NULL REFERENCES ledger.users (id),
    message     text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    status      text NOT NULL DEFAULT 'pending',
    fail_reason text
);
ALTER TABLE ledger.raw_transactions DROP CONSTRAINT IF EXISTS raw_transactions_status_check;
ALTER TABLE ledger.raw_transactions ADD CONSTRAINT raw_transactions_status_check CHECK (status IN ('pending', 'parsed', 'ignored', 'failed'));
CREATE INDEX IF NOT EXISTS raw_transactions_user_status ON ledger.raw_transactions (user_id, status, received_at);
