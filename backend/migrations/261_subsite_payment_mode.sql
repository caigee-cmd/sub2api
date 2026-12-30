-- New applications use platform collection. Never redirect an existing
-- merchant's receipts during an upgrade, even if its store is unpublished.
ALTER TABLE subsites
  ADD COLUMN payment_mode text NOT NULL DEFAULT 'platform' CHECK (payment_mode IN ('platform','independent')),
  ADD COLUMN pending_payment_mode text NOT NULL DEFAULT '',
  ADD COLUMN payment_mode_revision bigint NOT NULL DEFAULT 0 CHECK (payment_mode_revision>=0),
  ADD CONSTRAINT subsite_mode_request CHECK (pending_payment_mode='' OR
    (pending_payment_mode IN ('platform','independent') AND pending_payment_mode<>payment_mode));
UPDATE subsites s SET payment_mode='independent'
WHERE s.payment_instructions<>'' OR s.payment_qr_url<>''
   OR EXISTS (SELECT 1 FROM subsite_payment_channels ch WHERE ch.site_id=s.id)
   OR EXISTS (SELECT 1 FROM subsite_orders o WHERE o.site_id=s.id);

-- Platform snapshots are never offered as editable merchant channels. Each
-- order stays bound to the merchant, provider and price used at checkout.
ALTER TABLE subsite_payment_channels
  ADD COLUMN payment_mode text NOT NULL DEFAULT 'independent' CHECK (payment_mode IN ('platform','independent')),
  ADD CONSTRAINT subsite_platform_snapshot CHECK (payment_mode='independent' OR (retired_at IS NOT NULL AND NOT enabled)),
  ADD CONSTRAINT subsite_payment_channel_mode UNIQUE (site_id,provider,id,payment_mode);
ALTER TABLE subsite_orders
  ADD COLUMN payment_mode text NOT NULL DEFAULT 'independent' CHECK (payment_mode IN ('platform','independent')),
  ADD COLUMN platform_rate numeric(18,8),
  ADD COLUMN platform_instance_id text,
  ADD CONSTRAINT subsite_order_channel_mode FOREIGN KEY (site_id,provider,payment_channel_id,payment_mode)
    REFERENCES subsite_payment_channels(site_id,provider,id,payment_mode),
  ADD CONSTRAINT subsite_order_payment_basis CHECK (
    (payment_mode='independent' AND platform_rate IS NULL AND platform_instance_id IS NULL)
    OR (payment_mode='platform' AND payment_channel_id IS NOT NULL AND platform_instance_id IS NOT NULL
        AND btrim(platform_instance_id)<>'' AND platform_rate IS NOT NULL AND platform_rate>0 AND price_cny>=credit_usd*platform_rate)
  );
CREATE INDEX subsite_platform_payment_daily ON subsite_orders(platform_instance_id, reviewed_at)
  WHERE payment_mode='platform' AND status='approved';
