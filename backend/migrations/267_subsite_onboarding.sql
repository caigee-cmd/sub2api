-- Legacy applications have no recorded consent. Never backdate an acceptance.
ALTER TABLE subsites
    ADD COLUMN agreement_version varchar(32) NOT NULL DEFAULT '',
    ADD COLUMN agreement_accepted_at timestamptz,
    ADD COLUMN pricing_confirmed boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT subsite_agreement_pair CHECK (
        (agreement_version = '') = (agreement_accepted_at IS NULL)
    );

-- Keep live stores online. A draft must explicitly confirm prices before launch.
UPDATE subsites SET pricing_confirmed = true WHERE published AND status = 'approved';
