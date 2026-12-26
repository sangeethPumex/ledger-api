-- Undoes 019_budget_planner.sql. Run by hand. It drops only the four planner tables; nothing else references them.
DROP TABLE IF EXISTS ledger.budget_lines;
DROP TABLE IF EXISTS ledger.budget_plans;
DROP TABLE IF EXISTS ledger.budget_members;
DROP TABLE IF EXISTS ledger.budget_households;
DELETE FROM ledger.schema_migrations WHERE name = 'migrations/019_budget_planner.sql';
