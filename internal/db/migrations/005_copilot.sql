CREATE TABLE ledger.ai_chats (
    user_id    bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id         ledger.oid24 NOT NULL,
    title      text NOT NULL DEFAULT '',
    messages   jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(messages) = 'array'), -- free-form model output
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX ai_chats_updated ON ledger.ai_chats (user_id, updated_at DESC);

CREATE TABLE ledger.copilot_settings (
    user_id bigint PRIMARY KEY REFERENCES ledger.users (id) ON DELETE CASCADE,
    mode    text NOT NULL
);

CREATE TABLE ledger.nudges (
    user_id       bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id            text COLLATE "C" NOT NULL, -- hash of what the nudge is about, so it is never stored twice
    kind          text NOT NULL,
    title         text NOT NULL,
    body          text NOT NULL,
    tone          text NOT NULL CHECK (tone IN ('good', 'warn', 'bad', 'info')),
    action_label  text NOT NULL DEFAULT '',
    action_href   text NOT NULL DEFAULT '',
    ref           text NOT NULL DEFAULT '',
    stake_paise   bigint NOT NULL DEFAULT 0,
    state         text NOT NULL DEFAULT 'new' CHECK (state IN ('new', 'dismissed', 'acted')),
    snoozed_until timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX nudges_created ON ledger.nudges (user_id, created_at DESC);
CREATE INDEX nudges_new ON ledger.nudges (user_id, created_at DESC) WHERE state = 'new';

CREATE TABLE ledger.nudge_mutes (
    user_id bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    kind    text NOT NULL,
    enabled boolean NOT NULL, -- true: the user un-muted it, so it is never auto-muted again
    PRIMARY KEY (user_id, kind)
);

CREATE TABLE ledger.wants (
    user_id      bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id           ledger.oid24 NOT NULL,
    name         text NOT NULL,
    amount_paise bigint NOT NULL CHECK (amount_paise >= 0),
    need         boolean NOT NULL DEFAULT false,
    uses         integer NOT NULL DEFAULT 0,
    link         text NOT NULL DEFAULT '',
    remind_at    timestamptz,
    status       text NOT NULL CHECK (status IN ('parked', 'bought', 'dropped')),
    bought_at    timestamptz,
    glad         boolean,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX wants_created ON ledger.wants (user_id, created_at DESC);
