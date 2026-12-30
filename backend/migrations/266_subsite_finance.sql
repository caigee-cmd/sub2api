-- Pending and approved requests reserve the same money. A manual transfer
-- becomes final only when an operator records its unique external reference.
CREATE TABLE subsite_payouts (
    id bigserial PRIMARY KEY,
    site_id bigint NOT NULL REFERENCES subsites(id),
    request_id varchar(96) NOT NULL CHECK (request_id <> ''),
    amount_cny numeric(9,2) NOT NULL CHECK (amount_cny > 0 AND amount_cny <= 1000000),
    note varchar(120) NOT NULL CHECK (btrim(note) <> ''),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','paid','rejected')),
    created_at timestamptz NOT NULL DEFAULT now(),
    approved_by bigint REFERENCES users(id),
    approved_at timestamptz,
    rejected_by bigint REFERENCES users(id),
    rejected_at timestamptz,
    reason varchar(120) NOT NULL DEFAULT '',
    paid_by bigint REFERENCES users(id),
    paid_at timestamptz,
    proof varchar(120) NOT NULL DEFAULT '',
    UNIQUE (site_id,request_id),
    CHECK ((approved_at IS NULL) = (approved_by IS NULL)),
    CHECK (status = 'rejected' OR (status IN ('approved','paid')) = (approved_at IS NOT NULL)),
    CHECK ((status = 'rejected') = (rejected_by IS NOT NULL)
        AND (status = 'rejected') = (rejected_at IS NOT NULL)
        AND (status = 'rejected') = (btrim(reason) <> '')),
    CHECK ((status = 'paid') = (paid_by IS NOT NULL)
        AND (status = 'paid') = (paid_at IS NOT NULL)
        AND (status = 'paid') = (btrim(proof) <> ''))
);
CREATE UNIQUE INDEX subsite_payout_proof ON subsite_payouts(lower(proof)) WHERE status='paid';
CREATE INDEX subsite_payout_history ON subsite_payouts(site_id,id DESC);
CREATE INDEX subsite_payout_open ON subsite_payouts(site_id) WHERE status IN ('pending','approved');
CREATE INDEX subsite_order_reconciliation ON subsite_orders(site_id,expires_at)
    WHERE payment_channel_id IS NOT NULL AND status='pending';

-- Keep the original payment, receipt claim and usage ledger intact. One
-- confirmed external refund/chargeback per order, at the original value.
CREATE TABLE subsite_reversals (
    order_id bigint PRIMARY KEY REFERENCES subsite_orders(id),
    kind text NOT NULL CHECK (kind IN ('refund','chargeback')),
    proof varchar(120) NOT NULL CHECK (btrim(proof) <> ''),
    reason varchar(120) NOT NULL CHECK (btrim(reason) <> ''),
    commission_cny numeric(34,18) NOT NULL CHECK (commission_cny >= 0),
    admin_id bigint NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX subsite_reversal_proof ON subsite_reversals(lower(proof));
ALTER TABLE subsite_wallet_entries
    DROP CONSTRAINT subsite_wallet_entries_kind_check,
    DROP CONSTRAINT subsite_wallet_entries_check1,
    ADD CONSTRAINT subsite_wallet_direction CHECK (
        (kind IN ('funding','order','redeem') AND amount > 0) OR kind = 'adjustment'
        OR (kind IN ('refund','chargeback') AND amount < 0)
    );
