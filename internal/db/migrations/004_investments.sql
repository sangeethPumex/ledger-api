CREATE TABLE ledger.funds (
    user_id          bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id               ledger.oid24 NOT NULL,
    code             bigint NOT NULL,
    name             text NOT NULL,
    fund_house       text NOT NULL DEFAULT '',
    platform         text NOT NULL DEFAULT '',
    account_id       ledger.oid24,
    type             text NOT NULL CHECK (type IN ('Equity', 'Debt', 'Metal', 'Foreign')),
    membership       text NOT NULL CHECK (membership IN ('Genius', 'Standalone')),
    units            numeric NOT NULL DEFAULT 0 CHECK (units >= 0),
    avg_nav          numeric NOT NULL DEFAULT 0 CHECK (avg_nav >= 0),
    invested_paise   bigint NOT NULL DEFAULT 0,
    nav              numeric,
    nav_date         date,
    sip_amount_paise bigint,    -- NULL: no SIP of its own
    sip_day          smallint CHECK (sip_day BETWEEN 0 AND 31),
    sip_status       text NOT NULL DEFAULT '' CHECK (sip_status IN ('', 'active', 'paused', 'cancelled')),
    status           text NOT NULL DEFAULT '' CHECK (status IN ('', 'active', 'exited')),
    joined_on        date,
    exited_on        date,
    proceeds_paise   bigint,
    PRIMARY KEY (user_id, id),
    FOREIGN KEY (user_id, account_id) REFERENCES ledger.accounts (user_id, id) ON DELETE SET NULL (account_id)
);
CREATE INDEX funds_account ON ledger.funds (user_id, account_id);

CREATE TABLE ledger.fund_instalments (
    user_id      bigint NOT NULL,
    fund_id      ledger.oid24 NOT NULL,
    position     integer NOT NULL,
    day          date NOT NULL,
    amount_paise bigint NOT NULL,
    PRIMARY KEY (user_id, fund_id, position),
    FOREIGN KEY (user_id, fund_id) REFERENCES ledger.funds (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.genius_sips ( -- the single monthly SIP of the Genius basket
    user_id      bigint PRIMARY KEY REFERENCES ledger.users (id) ON DELETE CASCADE,
    amount_paise bigint NOT NULL,
    day          smallint NOT NULL CHECK (day BETWEEN 0 AND 31),
    status       text NOT NULL DEFAULT '' CHECK (status IN ('', 'active', 'paused', 'cancelled')),
    account_id   ledger.oid24,
    FOREIGN KEY (user_id, account_id) REFERENCES ledger.accounts (user_id, id) ON DELETE SET NULL (account_id)
);

CREATE TABLE ledger.sip_changes (
    user_id    bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    fund_id    ledger.oid24, -- NULL: the Genius basket
    position   integer NOT NULL,
    day        date NOT NULL,
    from_paise bigint NOT NULL,
    to_paise   bigint NOT NULL,
    UNIQUE NULLS NOT DISTINCT (user_id, fund_id, position),
    FOREIGN KEY (user_id, fund_id) REFERENCES ledger.funds (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.stocks ( -- one row per purchase lot
    user_id   bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id        ledger.oid24 NOT NULL,
    symbol    text NOT NULL CHECK (symbol <> ''),
    quantity  numeric NOT NULL CHECK (quantity > 0),
    buy_price numeric NOT NULL CHECK (buy_price >= 0),
    buy_date  date,
    platform  text NOT NULL DEFAULT '',
    PRIMARY KEY (user_id, id)
);
CREATE INDEX stocks_symbol ON ledger.stocks (user_id, symbol, buy_date);

CREATE TABLE ledger.stock_quotes ( -- market data, the same for everyone
    symbol       text PRIMARY KEY,
    name         text NOT NULL DEFAULT '',
    domain       text NOT NULL DEFAULT '',
    domain_tried boolean NOT NULL DEFAULT false,
    price        numeric NOT NULL DEFAULT 0,
    prev_close   numeric NOT NULL DEFAULT 0,
    fetched_at   timestamptz NOT NULL
);

CREATE TABLE ledger.portfolio_targets (
    user_id bigint PRIMARY KEY REFERENCES ledger.users (id) ON DELETE CASCADE,
    equity  numeric NOT NULL,
    debt    numeric NOT NULL,
    gold    numeric NOT NULL,
    cash    numeric NOT NULL
);

CREATE TABLE ledger.income (
    user_id      bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id           ledger.oid24 NOT NULL,
    day          date NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('dividend', 'interest')),
    source       text NOT NULL,
    amount_paise bigint NOT NULL CHECK (amount_paise > 0),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX income_day ON ledger.income (user_id, day DESC);

CREATE TABLE ledger.profiles (
    user_id               bigint PRIMARY KEY REFERENCES ledger.users (id) ON DELETE CASCADE,
    salary_paise          bigint NOT NULL DEFAULT 0,
    salary_day            smallint NOT NULL DEFAULT 1 CHECK (salary_day BETWEEN 0 AND 31),
    sip_paise             bigint NOT NULL DEFAULT 0,
    fixed_monthly_paise   bigint NOT NULL DEFAULT 0,
    buffer_target_paise   bigint NOT NULL DEFAULT 0,
    mf_invested_paise     bigint NOT NULL DEFAULT 0,
    mf_current_paise      bigint NOT NULL DEFAULT 0,
    stocks_invested_paise bigint NOT NULL DEFAULT 0,
    stocks_current_paise  bigint NOT NULL DEFAULT 0,
    other_invested_paise  bigint NOT NULL DEFAULT 0,
    other_current_paise   bigint NOT NULL DEFAULT 0,
    goals                 text NOT NULL DEFAULT '',
    prior_month           text NOT NULL DEFAULT '' CHECK (prior_month ~ '^([0-9]{4}-[0-9]{2})?$'),
    prior_spent_paise     bigint NOT NULL DEFAULT 0,
    prior_income_paise    bigint NOT NULL DEFAULT 0,
    memory                text[] NOT NULL DEFAULT '{}',
    updated_at            timestamptz
);

CREATE TABLE ledger.daily_snapshots (
    user_id               bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    day                   date NOT NULL,
    cash_paise            bigint NOT NULL,
    stocks_invested_paise bigint NOT NULL,
    stocks_value_paise    bigint NOT NULL,
    mf_invested_paise     bigint NOT NULL,
    mf_value_paise        bigint NOT NULL,
    other_invested_paise  bigint NOT NULL,
    other_value_paise     bigint NOT NULL,
    invested_paise        bigint NOT NULL,
    investments_paise     bigint NOT NULL,
    net_worth_paise       bigint NOT NULL,
    owed_paise            bigint,
    card_used_paise       bigint,
    spent_paise           bigint NOT NULL,
    spent_month_paise     bigint NOT NULL,
    spend_txns            integer NOT NULL,
    income_paise          bigint NOT NULL,
    card_payments_paise   bigint NOT NULL,
    valuation             text NOT NULL CHECK (valuation IN ('market', 'cost')),
    source                text NOT NULL CHECK (source IN ('live', 'backfill')),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, day)
);

CREATE TABLE ledger.snapshot_accounts ( -- name, bank and last4 are as they were on that day
    user_id    bigint NOT NULL,
    day        date NOT NULL,
    account_id ledger.oid24 NOT NULL,
    position   integer NOT NULL,
    name       text NOT NULL,
    bank       text NOT NULL,
    last4      text NOT NULL,
    paise      bigint NOT NULL,
    PRIMARY KEY (user_id, day, account_id),
    FOREIGN KEY (user_id, day) REFERENCES ledger.daily_snapshots (user_id, day) ON DELETE CASCADE,
    FOREIGN KEY (user_id, account_id) REFERENCES ledger.accounts (user_id, id) ON DELETE CASCADE
);
CREATE INDEX snapshot_accounts_account ON ledger.snapshot_accounts (user_id, account_id);

CREATE TABLE ledger.networth_months (
    user_id           bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    month             date NOT NULL CHECK (extract(day FROM month) = 1),
    recorded_on       date NOT NULL,
    net_worth_paise   bigint NOT NULL,
    owed_paise        bigint,
    cash_paise        bigint,
    investments_paise bigint,
    PRIMARY KEY (user_id, month)
);
