-- Budget planner: a plan is a draft, then finalised, then closed once its month is over. Additive: existing plans become drafts.
-- Undo with migrations/down/020_budget_plan_lifecycle.down.sql (run by hand).

ALTER TABLE ledger.budget_plans
    ADD COLUMN status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'finalised', 'closed'));

-- The history of a plan: one row per status change, holding the plan as it stood then. The first 'finalised' row is the baseline.
CREATE TABLE ledger.budget_revisions (
    user_id    bigint NOT NULL,
    id         ledger.oid24 NOT NULL,
    plan_id    ledger.oid24 NOT NULL,
    event      text NOT NULL CHECK (event IN ('finalised', 'reopened', 'closed')),
    snapshot   jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    FOREIGN KEY (user_id, plan_id) REFERENCES ledger.budget_plans (user_id, id) ON DELETE CASCADE
);
CREATE INDEX budget_revisions_plan ON ledger.budget_revisions (user_id, plan_id, created_at);
