-- One payment can fund at most one order per storefront. For manual orders
-- the customer submits the payment reference; online orders acquire the same
-- identifier from the gateway only after successful verification. An unverified
-- manual submission must never reserve a gateway payment.
CREATE UNIQUE INDEX IF NOT EXISTS subsite_orders_credited_receipt
  ON subsite_orders(site_id,lower(COALESCE(trade_no,reference)))
  WHERE status='approved';
