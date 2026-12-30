-- Until an owner publishes, existing memberships keep their original billing.
ALTER TABLE subsites
  ADD COLUMN published boolean NOT NULL DEFAULT false,
  ADD COLUMN registration_open boolean NOT NULL DEFAULT true,
  ADD COLUMN supply_balance numeric(20,10) NOT NULL DEFAULT 0,
  ADD COLUMN logo_url text NOT NULL DEFAULT '',
  ADD COLUMN payment_instructions text NOT NULL DEFAULT '',
  ADD COLUMN payment_qr_url text NOT NULL DEFAULT '',
  ADD COLUMN custom_domain text NOT NULL DEFAULT '',
  ADD COLUMN domain_token text NOT NULL DEFAULT '',
  ADD COLUMN domain_verified_at timestamptz;
CREATE UNIQUE INDEX subsites_verified_host ON subsites(custom_domain) WHERE domain_verified_at IS NOT NULL;

-- A storefront identity never shares a users row with a main-site customer.
-- Its system-only user supplies the normal balance/quota/key relationships.
ALTER TABLE subsite_customers
  ADD COLUMN email text,
  ADD COLUMN password_hash text,
  ADD CONSTRAINT storefront_login_pair CHECK ((email IS NULL) = (password_hash IS NULL));
CREATE UNIQUE INDEX storefront_email ON subsite_customers(site_id, lower(email)) WHERE email IS NOT NULL;
CREATE UNIQUE INDEX storefront_user ON subsite_customers(user_id) WHERE email IS NOT NULL;
CREATE TABLE subsite_sessions (
  token_hash bytea PRIMARY KEY,
  customer_id bigint NOT NULL REFERENCES subsite_customers(id) ON DELETE CASCADE,
  host text NOT NULL,
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX subsite_sessions_expiry ON subsite_sessions(expires_at);
CREATE INDEX subsite_sessions_customer ON subsite_sessions(customer_id,created_at DESC);

-- Historical amounts are final and never recomputed from today's prices.
CREATE TABLE subsite_sales (
  id bigserial PRIMARY KEY,
  site_id bigint NOT NULL REFERENCES subsites(id),
  customer_id bigint NOT NULL REFERENCES subsite_customers(id),
  api_key_id bigint NOT NULL,
  request_id text NOT NULL,
  group_id bigint NOT NULL,
  base_cost numeric(20,10) NOT NULL CHECK(base_cost >= 0),
  retail_cost numeric(20,10) NOT NULL,
  supply_cost numeric(20,10) NOT NULL CHECK(supply_cost >= 0 AND supply_cost <= retail_cost),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(api_key_id,request_id)
);
CREATE INDEX subsite_sales_site ON subsite_sales(site_id,created_at DESC,id DESC);
CREATE INDEX subsite_sales_customer ON subsite_sales(customer_id,created_at DESC,id DESC);
