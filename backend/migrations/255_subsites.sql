-- Approved subsites are configuration drafts, not live hosts or billing rules.
CREATE TABLE IF NOT EXISTS subsites (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    name VARCHAR(32) NOT NULL,
    slug VARCHAR(32) NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,30}[a-z0-9]$'),
    contact VARCHAR(80) NOT NULL,
    note VARCHAR(300) NOT NULL DEFAULT '',
    status VARCHAR(10) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
    reason VARCHAR(200) NOT NULL DEFAULT '',
    support VARCHAR(80) NOT NULL DEFAULT '',
    announcement VARCHAR(300) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- A rejected application must not reserve a name indefinitely.
CREATE UNIQUE INDEX IF NOT EXISTS subsites_reserved_slug ON subsites (slug) WHERE status <> 'rejected';

CREATE TABLE IF NOT EXISTS subsite_rates (
    site_id BIGINT NOT NULL REFERENCES subsites(id) ON DELETE CASCADE,
    group_id BIGINT NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    supply NUMERIC(7,4) NOT NULL CHECK (supply > 0 AND supply <= 100),
    retail NUMERIC(7,4) NOT NULL CHECK (retail >= supply AND retail <= 100),
    PRIMARY KEY (site_id, group_id)
);
CREATE INDEX IF NOT EXISTS subsite_rates_group_id ON subsite_rates(group_id);
