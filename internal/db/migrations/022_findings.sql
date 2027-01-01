-- What the app noticed by itself: issues, predictions, recommendations and questions for the user, shown on the pages they concern.
CREATE TABLE ledger.findings (
    user_id     bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id          text COLLATE "C" NOT NULL, -- hash of what it is about, so it is never raised twice
    kind        text NOT NULL,
    type        text NOT NULL CHECK (type IN ('issue', 'prediction', 'recommendation', 'question', 'brief')),
    pages       text[] NOT NULL DEFAULT '{}',
    title       text NOT NULL,
    body        text NOT NULL,             -- written by code from recorded figures
    tone        text NOT NULL CHECK (tone IN ('good', 'warn', 'bad', 'info')),
    href        text NOT NULL DEFAULT '',
    stake_paise bigint NOT NULL DEFAULT 0,
    action      jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(action) = 'object'), -- what accepting it does
    ai_note     text NOT NULL DEFAULT '',  -- written by the model
    ai_at       timestamptz,               -- when the model was last asked
    -- open: waiting for the user. done, dismissed: the user's answer, never raised again. resolved: no longer true.
    state       text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'dismissed', 'resolved')),
    outcome     text NOT NULL DEFAULT '',  -- how a prediction turned out
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX findings_open ON ledger.findings (user_id, stake_paise DESC) WHERE state = 'open';
