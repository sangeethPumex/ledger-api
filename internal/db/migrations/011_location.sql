-- Where a payment was made, from the phone that forwarded the SMS. The ingest Lambda writes the raw columns; Parse copies them to the
-- transaction. Every column is optional. IF NOT EXISTS keeps this safe on a database where the Lambda change already added the raw ones.
ALTER TABLE ledger.raw_transactions ADD COLUMN IF NOT EXISTS lat double precision;
ALTER TABLE ledger.raw_transactions ADD COLUMN IF NOT EXISTS lng double precision;
ALTER TABLE ledger.raw_transactions ADD COLUMN IF NOT EXISTS location_accuracy_m integer;

ALTER TABLE ledger.transactions ADD COLUMN IF NOT EXISTS lat double precision CHECK (lat BETWEEN -90 AND 90);
ALTER TABLE ledger.transactions ADD COLUMN IF NOT EXISTS lng double precision CHECK (lng BETWEEN -180 AND 180);
ALTER TABLE ledger.transactions ADD COLUMN IF NOT EXISTS location_accuracy_m integer CHECK (location_accuracy_m >= 0);
ALTER TABLE ledger.transactions ADD CONSTRAINT transactions_location_pair CHECK ((lat IS NULL) = (lng IS NULL));

CREATE INDEX transactions_located ON ledger.transactions (user_id, received_at DESC) WHERE lat IS NOT NULL;
