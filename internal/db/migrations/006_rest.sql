CREATE TABLE ledger.vehicles (
    user_id           bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id                ledger.oid24 NOT NULL,
    kind              text NOT NULL CHECK (kind IN ('car', 'bike')),
    name              text NOT NULL,
    make              text NOT NULL DEFAULT '',
    model             text NOT NULL DEFAULT '',
    year              integer NOT NULL DEFAULT 0,
    plate             text NOT NULL DEFAULT '',
    fuel              text NOT NULL CHECK (fuel IN ('petrol', 'diesel', 'cng', 'electric')),
    tank_litres       numeric NOT NULL DEFAULT 0,
    claimed_kmpl      numeric NOT NULL DEFAULT 0,
    odometer_km       integer NOT NULL DEFAULT 0,
    insurance_type    text NOT NULL DEFAULT '' CHECK (insurance_type IN ('', 'comprehensive', 'third_party', 'own_damage')),
    insurer           text NOT NULL DEFAULT '',
    policy_no         text NOT NULL DEFAULT '',
    insurance_expires date,
    premium_paise     bigint NOT NULL DEFAULT 0,
    idv_paise         bigint NOT NULL DEFAULT 0,
    puc_expires       date,
    service_km        integer NOT NULL DEFAULT 0,
    service_months    integer NOT NULL DEFAULT 0,
    bought_on         date,
    service_planned   date,
    photo             text NOT NULL DEFAULT '', -- bucket key
    reminded          text[] NOT NULL DEFAULT '{}',
    created_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE TABLE ledger.vehicle_docs (
    user_id      bigint NOT NULL,
    vehicle_id   ledger.oid24 NOT NULL,
    id           ledger.oid24 NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('insurance', 'rc', 'puc', 'service', 'receipt', 'other')),
    name         text NOT NULL,
    object_key   text NOT NULL,
    content_type text NOT NULL,
    size_bytes   bigint NOT NULL,
    uploaded_at  timestamptz NOT NULL,
    PRIMARY KEY (user_id, vehicle_id, id),
    FOREIGN KEY (user_id, vehicle_id) REFERENCES ledger.vehicles (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.vehicle_logs (
    user_id        bigint NOT NULL,
    id             ledger.oid24 NOT NULL,
    vehicle_id     ledger.oid24 NOT NULL,
    kind           text NOT NULL CHECK (kind IN ('fuel', 'service', 'repair', 'parts', 'wash', 'toll', 'parking', 'fine', 'trip', 'other')),
    day            date NOT NULL,
    odometer_km    integer NOT NULL DEFAULT 0,
    amount_paise   bigint NOT NULL DEFAULT 0 CHECK (amount_paise >= 0),
    litres         numeric NOT NULL DEFAULT 0,
    full_tank      boolean NOT NULL DEFAULT false,
    place          text NOT NULL DEFAULT '',
    from_place     text NOT NULL DEFAULT '',
    trip_km        integer NOT NULL DEFAULT 0,
    note           text NOT NULL DEFAULT '',
    transaction_id ledger.oid24,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    FOREIGN KEY (user_id, vehicle_id) REFERENCES ledger.vehicles (user_id, id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, transaction_id) REFERENCES ledger.transactions (user_id, id) ON DELETE SET NULL (transaction_id)
);
CREATE INDEX vehicle_logs_vehicle ON ledger.vehicle_logs (user_id, vehicle_id, day DESC);
CREATE INDEX vehicle_logs_txn ON ledger.vehicle_logs (user_id, transaction_id) WHERE transaction_id IS NOT NULL;

CREATE TABLE ledger.jogger_lists (
    user_id    bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id         ledger.oid24 NOT NULL,
    title      text NOT NULL,
    kind       text NOT NULL CHECK (kind IN ('shopping', 'reminder')),
    note       text NOT NULL DEFAULT '',
    remind_at  timestamptz NOT NULL,
    lead_mins  integer[] NOT NULL DEFAULT '{}',
    notified   integer[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);
CREATE INDEX jogger_lists_remind ON ledger.jogger_lists (user_id, remind_at);

CREATE TABLE ledger.jogger_items (
    user_id   bigint NOT NULL,
    list_id   ledger.oid24 NOT NULL,
    id        text NOT NULL,
    position  integer NOT NULL,
    name      text NOT NULL,
    est_paise bigint NOT NULL DEFAULT 0,
    bought    boolean NOT NULL DEFAULT false,
    PRIMARY KEY (user_id, list_id, id),
    FOREIGN KEY (user_id, list_id) REFERENCES ledger.jogger_lists (user_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger.jogger_push (
    user_id    bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    endpoint   text NOT NULL,
    p256dh     text NOT NULL,
    auth       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, endpoint)
);

CREATE TABLE ledger.alerts (
    user_id         bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id              ledger.oid24 NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('stock', 'fund')),
    ref             text NOT NULL,
    name            text NOT NULL,
    op              text NOT NULL CHECK (op IN ('above', 'below')),
    price           numeric NOT NULL CHECK (price > 0),
    created_at      timestamptz NOT NULL DEFAULT now(),
    triggered_at    timestamptz,
    triggered_price numeric,
    PRIMARY KEY (user_id, id)
);
CREATE INDEX alerts_waiting ON ledger.alerts (user_id, created_at) WHERE triggered_at IS NULL;

CREATE TABLE ledger.saved_views (
    user_id bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id      ledger.oid24 NOT NULL,
    name    text NOT NULL CHECK (name <> ''),
    filter  jsonb NOT NULL CHECK (jsonb_typeof(filter) = 'object'), -- the list page's query parameters
    PRIMARY KEY (user_id, id),
    UNIQUE (user_id, name)
);
