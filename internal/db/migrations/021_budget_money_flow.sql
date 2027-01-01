-- Budget planner: which account pays each line, who it goes to, and which account each partner's salary lands in. Additive, all optional.
-- Undo with migrations/down/021_budget_money_flow.down.sql (run by hand).

ALTER TABLE ledger.budget_lines
    ADD COLUMN account_id ledger.oid24,
    ADD COLUMN vendor_id  ledger.oid24,
    ADD FOREIGN KEY (user_id, account_id) REFERENCES ledger.accounts (user_id, id) ON DELETE SET NULL (account_id),
    ADD FOREIGN KEY (user_id, vendor_id) REFERENCES ledger.vendors (user_id, id) ON DELETE SET NULL (vendor_id);
CREATE INDEX budget_lines_account ON ledger.budget_lines (user_id, account_id) WHERE account_id IS NOT NULL;
CREATE INDEX budget_lines_vendor ON ledger.budget_lines (user_id, vendor_id) WHERE vendor_id IS NOT NULL;

ALTER TABLE ledger.budget_members
    ADD COLUMN salary_account_id ledger.oid24,
    ADD FOREIGN KEY (user_id, salary_account_id) REFERENCES ledger.accounts (user_id, id) ON DELETE SET NULL (salary_account_id);
