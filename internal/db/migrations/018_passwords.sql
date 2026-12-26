-- Sign-in lives in this database now (it used to be Neon Auth). A person signs in with their name or email and a password;
-- cmd/setlogin sets both. auth_user_id (the old Neon Auth id) is no longer read; drop it once Neon is gone.
ALTER TABLE ledger.users ADD COLUMN IF NOT EXISTS email text UNIQUE;
ALTER TABLE ledger.users ADD COLUMN IF NOT EXISTS password_hash text; -- bcrypt; NULL means they cannot sign in

-- A session is a random token the browser holds. Only its sha256 is stored, so a copy of this table cannot be used to sign in.
CREATE TABLE IF NOT EXISTS ledger.sessions (
    token_hash bytea PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS sessions_user ON ledger.sessions (user_id);
CREATE INDEX IF NOT EXISTS sessions_expires ON ledger.sessions (expires_at);
