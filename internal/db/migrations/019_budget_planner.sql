-- Couple budget planner, step 1: a household, its monthly plans and their lines. Additive: no existing table or row is touched.
-- Undo with migrations/down/019_budget_planner.down.sql (run by hand; the runner only applies migrations/*.sql).
-- Money is integer paise. A share between the two partners is basis points of partner A (0..10000), never a float.
-- Every table is keyed by (user_id, id) like the rest of the schema; user_id is the owner, and the partner is a member, not a second owner.

CREATE TABLE ledger.budget_households (
    user_id            bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id                 ledger.oid24 NOT NULL,
    name               text NOT NULL DEFAULT '' CHECK (length(name) <= 60),
    default_split      text NOT NULL DEFAULT 'equal' CHECK (default_split IN ('equal', 'income', 'custom')),
    default_split_a_bp integer NOT NULL DEFAULT 5000 CHECK (default_split_a_bp BETWEEN 0 AND 10000),
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    UNIQUE (user_id) -- one household per owner for now
);

CREATE TABLE ledger.budget_members (
    user_id        bigint NOT NULL,
    household_id   ledger.oid24 NOT NULL,
    slot           text NOT NULL CHECK (slot IN ('a', 'b')),
    name           text NOT NULL CHECK (name <> '' AND length(name) <= 60),
    linked_user_id bigint REFERENCES ledger.users (id) ON DELETE SET NULL, -- whose real transactions the suggestions may read (step 3); NULL: manual entry only
    income_paise   bigint NOT NULL DEFAULT 0 CHECK (income_paise >= 0),   -- the usual monthly income; a new plan starts from it
    PRIMARY KEY (user_id, household_id, slot),
    FOREIGN KEY (user_id, household_id) REFERENCES ledger.budget_households (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.budget_plans (
    user_id        bigint NOT NULL,
    id             ledger.oid24 NOT NULL,
    household_id   ledger.oid24 NOT NULL,
    month          date NOT NULL CHECK (extract(day FROM month) = 1),
    income_a_paise bigint NOT NULL DEFAULT 0 CHECK (income_a_paise >= 0),
    income_b_paise bigint NOT NULL DEFAULT 0 CHECK (income_b_paise >= 0),
    buffer_paise   bigint NOT NULL DEFAULT 0 CHECK (buffer_paise >= 0), -- allowance for small spends the SMS feed misses
    note           text NOT NULL DEFAULT '' CHECK (length(note) <= 500),
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    UNIQUE (user_id, household_id, month),
    FOREIGN KEY (user_id, household_id) REFERENCES ledger.budget_households (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.budget_lines (
    user_id       bigint NOT NULL,
    id            ledger.oid24 NOT NULL,
    plan_id       ledger.oid24 NOT NULL,
    position      integer NOT NULL DEFAULT 0,
    name          text NOT NULL CHECK (name <> '' AND length(name) <= 80),
    -- commitment: rent, EMI, insurance. essential/flexible: day-to-day spending. card_dues: statements falling due (settlement of
    -- earlier months, never a second copy of the purchases). investment: SIPs and goals. wedding: kept out of the normal baseline.
    bucket        text NOT NULL CHECK (bucket IN ('commitment', 'essential', 'flexible', 'card_dues', 'investment', 'wedding', 'other')),
    category_id   ledger.oid24,
    owner         text NOT NULL DEFAULT 'shared' CHECK (owner IN ('a', 'b', 'shared')),
    split_mode    text NOT NULL DEFAULT 'equal' CHECK (split_mode IN ('equal', 'income', 'custom')), -- only read when owner = 'shared'
    split_a_bp    integer NOT NULL DEFAULT 5000 CHECK (split_a_bp BETWEEN 0 AND 10000),             -- only read when split_mode = 'custom'
    amount_type   text NOT NULL CHECK (amount_type IN ('fixed', 'estimated', 'tapering', 'ends')),
    -- fixed: the amount. estimated: the expected amount. tapering: the normal amount once it has settled.
    -- ends: the amount each month up to and including ends_month.
    amount_paise  bigint NOT NULL DEFAULT 0 CHECK (amount_paise >= 0),
    low_paise     bigint CHECK (low_paise >= 0),   -- estimated only
    high_paise    bigint CHECK (high_paise >= 0),  -- estimated only
    start_paise   bigint CHECK (start_paise >= 0), -- tapering only: the amount before it settles
    settles_month date CHECK (extract(day FROM settles_month) = 1), -- tapering only: first month at the normal amount
    ends_month    date CHECK (extract(day FROM ends_month) = 1),    -- ends only: last month the line applies
    on_card       boolean NOT NULL DEFAULT false,  -- paid on a credit card, so the cash leaves with a later bill
    note          text NOT NULL DEFAULT '' CHECK (length(note) <= 300),
    created_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    FOREIGN KEY (user_id, plan_id) REFERENCES ledger.budget_plans (user_id, id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, category_id) REFERENCES ledger.categories (user_id, id) ON DELETE SET NULL (category_id),
    CHECK (amount_type <> 'estimated' OR (low_paise IS NOT NULL AND high_paise IS NOT NULL AND low_paise <= amount_paise AND amount_paise <= high_paise)),
    CHECK (amount_type <> 'tapering' OR (start_paise IS NOT NULL AND settles_month IS NOT NULL)),
    CHECK (amount_type <> 'ends' OR ends_month IS NOT NULL)
);
CREATE INDEX budget_lines_plan ON ledger.budget_lines (user_id, plan_id, position);
CREATE INDEX budget_lines_category ON ledger.budget_lines (user_id, category_id) WHERE category_id IS NOT NULL;
