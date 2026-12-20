-- The reception site now sends replies too. Every earlier reply came from the wedding site, hence the default.
ALTER TABLE planner.card_rsvps ADD COLUMN event text NOT NULL DEFAULT 'wedding' CHECK (event IN ('wedding', 'reception'));
