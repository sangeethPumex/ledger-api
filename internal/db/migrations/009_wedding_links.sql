-- A bank payment that paid a wedding expense (the expense lives in the planner's database). One payment, one expense.
CREATE TABLE ledger.wedding_links (
    user_id        bigint NOT NULL,
    transaction_id ledger.oid24 NOT NULL,
    expense_id     ledger.oid24 NOT NULL,
    PRIMARY KEY (user_id, transaction_id),
    FOREIGN KEY (user_id, transaction_id) REFERENCES ledger.transactions (user_id, id) ON DELETE CASCADE
);
CREATE INDEX wedding_links_expense ON ledger.wedding_links (expense_id);
