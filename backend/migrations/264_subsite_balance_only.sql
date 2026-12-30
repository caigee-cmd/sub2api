-- Historical order snapshots and their original catalogue links remain
-- intact for reconciliation. Direct balance top-ups have no catalogue row.
ALTER TABLE subsite_orders
  ALTER COLUMN plan_id DROP NOT NULL,
  ALTER COLUMN plan_name SET DEFAULT '余额充值';
