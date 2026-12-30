-- Paired with subsite_platform_payment_daily for the shared instance cap.
CREATE INDEX subsite_platform_payment_pending ON subsite_orders(platform_instance_id,expires_at)
  WHERE payment_mode='platform' AND status='pending';
