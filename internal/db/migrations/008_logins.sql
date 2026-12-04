-- The id the planner stores for a person (paidBy, assignee, createdBy). cmd/setlogin sets it to their old planner-be user id.
ALTER TABLE ledger.users ADD COLUMN planner_id ledger.oid24 NOT NULL UNIQUE DEFAULT substr(replace(gen_random_uuid()::text, '-', ''), 1, 24);
