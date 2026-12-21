-- A credit card statement as the lender printed it. The latest one anchors the card's outstanding: its total due plus what happened since.
CREATE TABLE ledger.card_statements (
    user_id         bigint NOT NULL REFERENCES ledger.users (id) ON DELETE CASCADE,
    id              ledger.oid24 NOT NULL,
    card_id         ledger.oid24 NOT NULL,
    period_from     date NOT NULL,
    period_to       date NOT NULL,                              -- last day billed; spends and payments after it are not in the total
    statement_date  date NOT NULL,
    due_date        date NOT NULL,
    total_due_paise bigint NOT NULL,                            -- negative when the card is in credit
    min_due_paise   bigint NOT NULL CHECK (min_due_paise >= 0),
    opening_paise   bigint NOT NULL,
    spends_paise    bigint NOT NULL,
    charges_paise   bigint NOT NULL,                            -- interest and fees
    credits_paise   bigint NOT NULL,                            -- repayments and refunds
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id),
    UNIQUE (user_id, card_id, statement_date),
    FOREIGN KEY (user_id, card_id) REFERENCES ledger.credit_cards (user_id, id) ON DELETE CASCADE
);
