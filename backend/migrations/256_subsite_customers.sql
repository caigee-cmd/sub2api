-- Memberships are opt-in and local to one site. No account-wide reassignment.
CREATE TABLE IF NOT EXISTS subsite_invites (
    token_hash BYTEA PRIMARY KEY,
    site_id BIGINT NOT NULL REFERENCES subsites(id) ON DELETE CASCADE,
    label VARCHAR(40) NOT NULL CHECK (btrim(label) <> ''),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS subsite_invites_site_expiry ON subsite_invites(site_id, expires_at);

CREATE TABLE IF NOT EXISTS subsite_customers (
    id BIGSERIAL PRIMARY KEY,
    site_id BIGINT NOT NULL REFERENCES subsites(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    label VARCHAR(40) NOT NULL CHECK (btrim(label) <> ''),
    status VARCHAR(8) NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (site_id, user_id)
);
CREATE INDEX IF NOT EXISTS subsite_customers_by_user ON subsite_customers(user_id, id DESC);
CREATE INDEX IF NOT EXISTS subsite_customers_by_site ON subsite_customers(site_id, id DESC);

-- Immutable attribution survives ordinary soft deletion of a key. Only keys
-- created through a membership can be linked, never pre-existing personal keys.
CREATE TABLE IF NOT EXISTS subsite_customer_keys (
    api_key_id BIGINT PRIMARY KEY REFERENCES api_keys(id) ON DELETE CASCADE,
    customer_id BIGINT NOT NULL REFERENCES subsite_customers(id) ON DELETE CASCADE,
    group_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS subsite_keys_by_customer ON subsite_customer_keys(customer_id, api_key_id);
