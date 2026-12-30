-- Run by hand to undo 020. Drops the plan history and the status of every plan.
DROP TABLE IF EXISTS ledger.budget_revisions;
ALTER TABLE ledger.budget_plans DROP COLUMN IF EXISTS status;
DELETE FROM ledger.schema_migrations WHERE name = 'migrations/020_budget_plan_lifecycle.sql';
