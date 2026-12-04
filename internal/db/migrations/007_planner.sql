-- Wedding planner. Unlike schema ledger, these tables have no user_id: everyone who can sign in shares one wedding.
-- Only what the dashboard reads so far. ponytail: no foreign keys yet; add them with each page's write endpoints, after the Mongo copy.
CREATE SCHEMA planner;

CREATE TABLE planner.people (
    id     ledger.oid24 PRIMARY KEY,
    name   text NOT NULL,
    side   text NOT NULL CHECK (side IN ('bride', 'groom')),
    active boolean NOT NULL DEFAULT true
);

CREATE TABLE planner.settings (
    only_row           boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    couple_names       text NOT NULL DEFAULT '',
    total_budget_paise bigint NOT NULL DEFAULT 0,
    wedding            jsonb NOT NULL DEFAULT '{}', -- {date, time, venue, address}
    reception          jsonb NOT NULL DEFAULT '{}'
);

CREATE TABLE planner.categories (
    id           ledger.oid24 PRIMARY KEY,
    name         text NOT NULL,
    budget_paise bigint NOT NULL DEFAULT 0,
    sort_order   integer NOT NULL DEFAULT 0,
    icon         text NOT NULL DEFAULT ''
);

CREATE TABLE planner.vendors (
    id             ledger.oid24 PRIMARY KEY,
    name           text NOT NULL,
    category_id    ledger.oid24,
    events         text[] NOT NULL DEFAULT '{}',
    contact_name   text NOT NULL DEFAULT '',
    phone          text NOT NULL DEFAULT '',
    whatsapp       text NOT NULL DEFAULT '',
    email          text NOT NULL DEFAULT '',
    website        text NOT NULL DEFAULT '',
    instagram      text NOT NULL DEFAULT '',
    status         text NOT NULL DEFAULT 'considering' CHECK (status IN ('considering', 'shortlisted', 'booked', 'rejected')),
    rating         numeric NOT NULL DEFAULT 0 CHECK (rating BETWEEN 0 AND 5),
    notes          text NOT NULL DEFAULT '',
    attachment_ids text[] NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE planner.expenses (
    id               ledger.oid24 PRIMARY KEY,
    item             text NOT NULL,
    category_id      ledger.oid24,
    event            text NOT NULL DEFAULT 'wedding' CHECK (event IN ('wedding', 'reception', 'both')),
    vendor_id        ledger.oid24,
    kind             text NOT NULL DEFAULT 'expense' CHECK (kind IN ('expense', 'incoming')),
    received_paise   bigint NOT NULL DEFAULT 0 CHECK (received_paise >= 0),
    split_id         ledger.oid24,
    hotel_id         ledger.oid24,
    estimated_paise  bigint NOT NULL DEFAULT 0 CHECK (estimated_paise >= 0),
    actual_paise     bigint NOT NULL DEFAULT 0 CHECK (actual_paise >= 0),
    advance_paise    bigint NOT NULL DEFAULT 0 CHECK (advance_paise >= 0),
    paid_paise       bigint NOT NULL DEFAULT 0 CHECK (paid_paise >= 0),
    status           text NOT NULL DEFAULT 'planned' CHECK (status IN ('planned', 'booked', 'partially_paid', 'paid')),
    paid_by          ledger.oid24,
    payment_mode     text NOT NULL DEFAULT '',
    spent_at         timestamptz,
    due_date         timestamptz,
    notes            text NOT NULL DEFAULT '',
    receipt_ids      text[] NOT NULL DEFAULT '{}',
    shopping_item_id ledger.oid24,
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE planner.tasks (
    id          ledger.oid24 PRIMARY KEY,
    title       text NOT NULL,
    notes       text NOT NULL DEFAULT '',
    events      text[] NOT NULL DEFAULT '{}',
    timeframe   text NOT NULL DEFAULT '3–6 months',
    due_date    timestamptz,
    assignee_id ledger.oid24,
    priority    text NOT NULL DEFAULT 'medium' CHECK (priority IN ('low', 'medium', 'high')),
    done        boolean NOT NULL DEFAULT false,
    done_at     timestamptz,
    sort_order  integer NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE planner.guests (
    id                  ledger.oid24 PRIMARY KEY,
    name                text NOT NULL,
    side                text NOT NULL DEFAULT 'both' CHECK (side IN ('bride', 'groom', 'both')),
    group_name          text NOT NULL DEFAULT '',
    phone               text NOT NULL DEFAULT '',
    email               text NOT NULL DEFAULT '',
    events              text[] NOT NULL DEFAULT '{}',
    rsvp_wedding        text NOT NULL DEFAULT 'pending' CHECK (rsvp_wedding IN ('pending', 'yes', 'no', 'maybe')),
    rsvp_reception      text NOT NULL DEFAULT 'pending' CHECK (rsvp_reception IN ('pending', 'yes', 'no', 'maybe')),
    adults              integer NOT NULL DEFAULT 1 CHECK (adults >= 0),
    kids                integer NOT NULL DEFAULT 0 CHECK (kids >= 0),
    food                text NOT NULL DEFAULT 'veg' CHECK (food IN ('veg', 'non_veg', 'jain', 'vegan')),
    needs_accommodation boolean NOT NULL DEFAULT false,
    invitation_sent     boolean NOT NULL DEFAULT false,
    notes               text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE planner.hotels (
    id                   ledger.oid24 PRIMARY KEY,
    name                 text NOT NULL,
    address              text NOT NULL DEFAULT '',
    map_url              text NOT NULL DEFAULT '',
    contact              text NOT NULL DEFAULT '',
    check_in             timestamptz,
    check_out            timestamptz,
    rooms_booked         integer NOT NULL DEFAULT 0,
    cost_per_night_paise bigint NOT NULL DEFAULT 0,
    total_paise          bigint NOT NULL DEFAULT 0,
    advance_paise        bigint NOT NULL DEFAULT 0,
    confirmation_no      text NOT NULL DEFAULT '',
    attachment_ids       text[] NOT NULL DEFAULT '{}',
    created_at           timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE planner.hotel_rooms (
    id             ledger.oid24 PRIMARY KEY,
    hotel_id       ledger.oid24 NOT NULL REFERENCES planner.hotels (id) ON DELETE CASCADE,
    label          text NOT NULL DEFAULT '',
    room_type      text NOT NULL DEFAULT '',
    capacity       integer NOT NULL DEFAULT 2,
    adults         integer NOT NULL DEFAULT 0,
    kids           integer NOT NULL DEFAULT 0,
    infants        integer NOT NULL DEFAULT 0,
    meal_plan      text NOT NULL DEFAULT '',
    booking_id     text NOT NULL DEFAULT '',
    booked_by      text NOT NULL DEFAULT '',
    expires_on     timestamptz,
    rate_paise     bigint NOT NULL DEFAULT 0,
    total_paise    bigint NOT NULL DEFAULT 0,
    guest_ids      text[] NOT NULL DEFAULT '{}',
    occupant_names text[] NOT NULL DEFAULT '{}'
);

CREATE TABLE planner.shopping_items (
    id              ledger.oid24 PRIMARY KEY,
    name            text NOT NULL,
    category        text NOT NULL DEFAULT 'other',
    for_whom        text NOT NULL DEFAULT '',
    event           text NOT NULL DEFAULT 'wedding' CHECK (event IN ('wedding', 'reception', 'both')),
    estimated_paise bigint NOT NULL DEFAULT 0,
    actual_paise    bigint NOT NULL DEFAULT 0,
    store           text NOT NULL DEFAULT '',
    link            text NOT NULL DEFAULT '',
    image_url       text NOT NULL DEFAULT '',
    status          text NOT NULL DEFAULT 'to_buy' CHECK (status IN ('to_buy', 'ordered', 'bought')),
    notes           text NOT NULL DEFAULT '',
    expense_id      ledger.oid24,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE planner.gifts (
    id             ledger.oid24 PRIMARY KEY,
    guest_id       ledger.oid24,
    giver_name     text NOT NULL DEFAULT '',
    event          text NOT NULL DEFAULT 'wedding' CHECK (event IN ('wedding', 'reception')),
    type           text NOT NULL DEFAULT 'cash' CHECK (type IN ('cash', 'gold', 'silver', 'item', 'voucher', 'other')),
    amount_paise   bigint NOT NULL DEFAULT 0 CHECK (amount_paise >= 0),
    description    text NOT NULL DEFAULT '',
    received_by    ledger.oid24,
    thank_you_sent boolean NOT NULL DEFAULT false,
    notes          text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now()
);
