-- A vendor's own page: a few words about it and one picture (an S3 object key; '' when none).
ALTER TABLE ledger.vendors ADD COLUMN description text NOT NULL DEFAULT '';
ALTER TABLE ledger.vendors ADD COLUMN photo text NOT NULL DEFAULT '';
