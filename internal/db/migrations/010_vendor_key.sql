-- The payee name with case, spaces and punctuation gone ("TRANS ASIA", "TransAsia" and "trans-asia" all give "transasia"), or the UPI id
-- when the name is blank. The Vendors page groups payments without a vendor by it and links them by it.
CREATE FUNCTION ledger.vendor_key(raw_vendor text, upi_id text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    RETURN lower(regexp_replace(CASE WHEN raw_vendor <> '' THEN raw_vendor ELSE upi_id END, '[^[:alnum:]]', '', 'g'));

CREATE INDEX transactions_unlinked_key ON ledger.transactions (user_id, ledger.vendor_key(raw_vendor, upi_id)) WHERE vendor_id IS NULL;
