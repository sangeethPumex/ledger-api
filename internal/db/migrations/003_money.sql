CREATE TABLE ledger.emis (
    user_id        bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id             ledger.oid24 NOT NULL,
    name           text NOT NULL,
    kind           text NOT NULL DEFAULT '',
    amount_paise   bigint NOT NULL CHECK (amount_paise >= 0),
    due_day        smallint NOT NULL CHECK (due_day BETWEEN 0 AND 31),
    total          integer NOT NULL CHECK (total >= 0),
    paid           integer NOT NULL DEFAULT 0 CHECK (paid >= 0),
    rate           numeric,
    balance_paise  bigint,
    original_paise bigint,
    card_id        ledger.oid24,
    rate_type      text NOT NULL DEFAULT '' CHECK (rate_type IN ('', 'fixed', 'variable')),
    PRIMARY KEY (user_id, id),
    FOREIGN KEY (user_id, card_id) REFERENCES ledger.credit_cards (user_id, id) ON DELETE SET NULL (card_id)
);
CREATE INDEX emis_card ON ledger.emis (user_id, card_id) WHERE card_id IS NOT NULL;

CREATE TABLE ledger.emi_payments (
    user_id         bigint NOT NULL,
    emi_id          ledger.oid24 NOT NULL,
    id              ledger.oid24 NOT NULL,
    position        integer NOT NULL,
    paid_at         timestamptz NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('emi', 'extra')),
    amount_paise    bigint NOT NULL,
    principal_paise bigint NOT NULL,
    interest_paise  bigint NOT NULL,
    fees_paise      bigint NOT NULL,
    reduced_paise   bigint NOT NULL,
    PRIMARY KEY (user_id, emi_id, id),
    FOREIGN KEY (user_id, emi_id) REFERENCES ledger.emis (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.emi_rates (
    user_id  bigint NOT NULL,
    emi_id   ledger.oid24 NOT NULL,
    position integer NOT NULL,
    from_day date,              -- NULL: the rate the loan started with
    rate     numeric NOT NULL,
    PRIMARY KEY (user_id, emi_id, position),
    FOREIGN KEY (user_id, emi_id) REFERENCES ledger.emis (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.emi_periods ( -- the lender's statement, one row per billing period
    user_id         bigint NOT NULL,
    emi_id          ledger.oid24 NOT NULL,
    position        integer NOT NULL,
    from_day        date NOT NULL,
    to_day          date NOT NULL,
    interest_paise  bigint NOT NULL,
    emi_paise       bigint NOT NULL,
    extra_paise     bigint NOT NULL,
    principal_paise bigint NOT NULL,
    closing_paise   bigint NOT NULL,
    PRIMARY KEY (user_id, emi_id, position),
    FOREIGN KEY (user_id, emi_id) REFERENCES ledger.emis (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.mandates (
    user_id      bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id           ledger.oid24 NOT NULL,
    name         text NOT NULL,
    amount_paise bigint NOT NULL CHECK (amount_paise > 0),
    frequency    text NOT NULL CHECK (frequency IN ('monthly', 'quarterly', 'yearly', 'one-off')),
    next_due     date NOT NULL,
    account_id   ledger.oid24,
    category_id  ledger.oid24,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    FOREIGN KEY (user_id, account_id) REFERENCES ledger.accounts (user_id, id) ON DELETE SET NULL (account_id),
    FOREIGN KEY (user_id, category_id) REFERENCES ledger.categories (user_id, id) ON DELETE SET NULL (category_id)
);
CREATE INDEX mandates_account ON ledger.mandates (user_id, account_id);
CREATE INDEX mandates_category ON ledger.mandates (user_id, category_id);

CREATE TABLE ledger.mandate_payments ( -- the transaction the user linked to one due date
    user_id        bigint NOT NULL,
    mandate_id     ledger.oid24 NOT NULL,
    due_day        date NOT NULL,
    transaction_id ledger.oid24 NOT NULL,
    PRIMARY KEY (user_id, mandate_id, due_day),
    FOREIGN KEY (user_id, mandate_id) REFERENCES ledger.mandates (user_id, id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, transaction_id) REFERENCES ledger.transactions (user_id, id) ON DELETE CASCADE
);
CREATE INDEX mandate_payments_txn ON ledger.mandate_payments (user_id, transaction_id);

CREATE TABLE ledger.debts (
    user_id      bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id           ledger.oid24 NOT NULL,
    person       text NOT NULL CHECK (person <> ''),
    group_name   text NOT NULL DEFAULT '',
    source       text NOT NULL,
    note         text NOT NULL DEFAULT '',
    amount_paise bigint NOT NULL CHECK (amount_paise > 0),
    paid_at      timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX debts_created ON ledger.debts (user_id, created_at DESC);

CREATE TABLE ledger.budgets (
    user_id     bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id          ledger.oid24 NOT NULL,
    category_id ledger.oid24 NOT NULL,
    limit_paise bigint NOT NULL CHECK (limit_paise > 0),
    PRIMARY KEY (user_id, id),
    UNIQUE (user_id, category_id),
    FOREIGN KEY (user_id, category_id) REFERENCES ledger.categories (user_id, id) ON DELETE CASCADE
);
