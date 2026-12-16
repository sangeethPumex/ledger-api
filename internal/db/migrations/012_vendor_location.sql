-- A vendor with one fixed place (a shop, a petrol pump). Its payments show there unless the phone sent a place of its own.
ALTER TABLE ledger.vendors ADD COLUMN lat double precision CHECK (lat BETWEEN -90 AND 90);
ALTER TABLE ledger.vendors ADD COLUMN lng double precision CHECK (lng BETWEEN -180 AND 180);
ALTER TABLE ledger.vendors ADD CONSTRAINT vendors_location_pair CHECK ((lat IS NULL) = (lng IS NULL));
