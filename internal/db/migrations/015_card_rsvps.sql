-- Replies sent from the invitation card on the public wedding site. Shared by everyone who can sign in, like the rest of schema planner.
CREATE TABLE planner.card_rsvps (
    id          text PRIMARY KEY, -- made by the guest's device, so amending a reply changes its row
    name        text NOT NULL,
    attending   boolean NOT NULL,
    guests      integer NOT NULL CHECK (guests BETWEEN 0 AND 10), -- everyone coming, the signer included
    guest_names text[] NOT NULL DEFAULT '{}',                     -- the others coming with the signer
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
