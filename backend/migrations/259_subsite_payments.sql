-- Each publication writes a new credentials version. Only the current version
-- accepts new orders; old versions remain addressable by their original orders.
CREATE TABLE IF NOT EXISTS subsite_payment_channels (
  id bigserial PRIMARY KEY,
  site_id bigint NOT NULL REFERENCES subsites(id),
  provider text NOT NULL CHECK (provider IN ('alipay','wxpay')),
  merchant_hint text NOT NULL,
  encrypted_config text NOT NULL CHECK (encrypted_config <> ''),
  enabled boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  retired_at timestamptz,
  CHECK (retired_at IS NULL OR NOT enabled),
  UNIQUE (site_id,provider,id)
);
CREATE UNIQUE INDEX IF NOT EXISTS subsite_payment_current ON subsite_payment_channels(site_id,provider)
  WHERE retired_at IS NULL;

-- Manual orders retain NULL in each payment-specific identity column. The FK
-- prevents crossing site or provider boundaries even when rotating credentials.
ALTER TABLE subsite_orders
  ADD COLUMN IF NOT EXISTS payment_channel_id bigint,
  ADD COLUMN IF NOT EXISTS provider text,
  ADD COLUMN IF NOT EXISTS payment_request_id varchar(96),
  ADD COLUMN IF NOT EXISTS expires_at timestamptz,
  ADD COLUMN IF NOT EXISTS pay_url text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS qr_code text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS trade_no varchar(128);
ALTER TABLE subsite_orders
  DROP CONSTRAINT IF EXISTS subsite_orders_channel,
  DROP CONSTRAINT IF EXISTS subsite_orders_payment_fields,
  ADD CONSTRAINT subsite_orders_channel FOREIGN KEY(site_id,provider,payment_channel_id)
    REFERENCES subsite_payment_channels(site_id,provider,id),
  ADD CONSTRAINT subsite_orders_payment_fields CHECK (
    (payment_channel_id IS NULL AND provider IS NULL AND payment_request_id IS NULL AND expires_at IS NULL
      AND pay_url='' AND qr_code='' AND trade_no IS NULL)
    OR
    (payment_channel_id IS NOT NULL AND provider IS NOT NULL AND payment_request_id IS NOT NULL
      AND payment_request_id<>'' AND expires_at IS NOT NULL AND (status='approved')=(trade_no IS NOT NULL)
      AND (trade_no IS NULL OR btrim(trade_no)<>''))
  );
CREATE UNIQUE INDEX IF NOT EXISTS subsite_payment_request ON subsite_orders(site_id,customer_id,payment_request_id)
  WHERE payment_request_id IS NOT NULL;
-- Callback references cannot be reassigned, even when a checkout was closed.
CREATE UNIQUE INDEX IF NOT EXISTS subsite_payment_reference ON subsite_orders(reference)
  WHERE payment_channel_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS subsite_payment_trade ON subsite_orders(provider,trade_no)
  WHERE trade_no IS NOT NULL;
CREATE INDEX IF NOT EXISTS subsite_payment_pending ON subsite_orders(customer_id,expires_at)
  WHERE status='pending';
