-- Run by hand. Drops which account pays each line, its vendor and the salary accounts.
ALTER TABLE ledger.budget_lines DROP COLUMN account_id, DROP COLUMN vendor_id;
ALTER TABLE ledger.budget_members DROP COLUMN salary_account_id;
DELETE FROM ledger.schema_migrations WHERE name = 'migrations/021_budget_money_flow.sql';
