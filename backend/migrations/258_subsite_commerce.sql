-- A plan is immutable after creation, except for availability. Orders snapshot
-- both currencies so reconciliation never depends on today's catalogue.
CREATE UNIQUE INDEX subsite_customers_site_identity ON subsite_customers(site_id,id);
CREATE TABLE subsite_plans (
  id bigserial PRIMARY KEY,
  site_id bigint NOT NULL REFERENCES subsites(id),
  name varchar(40) NOT NULL CHECK (btrim(name) <> ''),
  price_cny numeric(9,2) NOT NULL CHECK (price_cny > 0 AND price_cny <= 1000000),
  credit_usd numeric(9,2) NOT NULL CHECK (credit_usd > 0 AND credit_usd <= 1000000),
  active boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(site_id,id)
);

CREATE TABLE subsite_orders (
  id bigserial PRIMARY KEY,
  site_id bigint NOT NULL,
  customer_id bigint NOT NULL,
  plan_id bigint NOT NULL,
  plan_name varchar(40) NOT NULL,
  price_cny numeric(9,2) NOT NULL CHECK (price_cny > 0),
  credit_usd numeric(9,2) NOT NULL CHECK (credit_usd > 0),
  reference varchar(80) NOT NULL CHECK (btrim(reference) <> ''),
  status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
  reason varchar(200) NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  reviewed_at timestamptz,
  CHECK ((status = 'pending') = (reviewed_at IS NULL)),
  CHECK (status <> 'rejected' OR btrim(reason) <> ''),
  FOREIGN KEY(site_id,customer_id) REFERENCES subsite_customers(site_id,id),
  FOREIGN KEY(site_id,plan_id) REFERENCES subsite_plans(site_id,id)
);
CREATE UNIQUE INDEX subsite_orders_active_reference ON subsite_orders(site_id,lower(reference)) WHERE status <> 'rejected';
CREATE INDEX subsite_orders_site ON subsite_orders(site_id,(status='pending') DESC,id DESC);
CREATE INDEX subsite_orders_customer ON subsite_orders(customer_id,id DESC);

-- Redeemable material is only shown to the issuing owner once.
CREATE TABLE subsite_codes (
  id bigserial PRIMARY KEY,
  site_id bigint NOT NULL REFERENCES subsites(id),
  digest bytea NOT NULL UNIQUE,
  hint char(4) NOT NULL,
  amount numeric(9,2) NOT NULL CHECK (amount > 0 AND amount <= 1000000),
  created_at timestamptz NOT NULL DEFAULT now(),
  customer_id bigint,
  redeemed_at timestamptz,
  CHECK ((customer_id IS NULL) = (redeemed_at IS NULL)),
  FOREIGN KEY(site_id,customer_id) REFERENCES subsite_customers(site_id,id)
);
CREATE INDEX subsite_codes_site ON subsite_codes(site_id,id DESC);

-- Append-only non-usage movements. The billing transaction already writes the
-- matching usage side into subsite_sales; do not double count those amounts.
CREATE TABLE subsite_wallet_entries (
  id bigserial PRIMARY KEY,
  site_id bigint NOT NULL REFERENCES subsites(id),
  customer_id bigint,
  kind text NOT NULL CHECK(kind IN ('funding','adjustment','order','redeem')),
  request_id varchar(96) NOT NULL CHECK (request_id <> ''),
  amount numeric(9,2) NOT NULL CHECK (amount BETWEEN -1000000 AND 1000000 AND amount <> 0),
  note varchar(120) NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((kind = 'funding') = (customer_id IS NULL)),
  CHECK (kind = 'adjustment' OR amount > 0),
  UNIQUE(site_id,kind,request_id),
  FOREIGN KEY(site_id,customer_id) REFERENCES subsite_customers(site_id,id)
);
CREATE INDEX subsite_wallet_site ON subsite_wallet_entries(site_id,created_at DESC,id DESC);
CREATE INDEX subsite_wallet_customer ON subsite_wallet_entries(customer_id,created_at DESC,id DESC);
