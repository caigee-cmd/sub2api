-- Only verified platform orders produce lots. Other wallet movements retain
-- the original supply-funded billing contract even after a mode switch.
CREATE TABLE subsite_platform_lots (
    id bigserial PRIMARY KEY,
    order_id bigint NOT NULL UNIQUE REFERENCES subsite_orders(id),
    site_id bigint NOT NULL,
    customer_id bigint NOT NULL,
    remaining_usd numeric(20,8) NOT NULL CHECK (remaining_usd >= 0),
    debt_repaid_usd numeric(20,8) NOT NULL CHECK (debt_repaid_usd >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (site_id,customer_id) REFERENCES subsite_customers(site_id,id)
);
CREATE INDEX subsite_platform_lots_available ON subsite_platform_lots(site_id,customer_id,id)
    WHERE remaining_usd>0;

ALTER TABLE subsite_sales
    ADD COLUMN platform_retail_usd numeric(20,10) NOT NULL DEFAULT 0,
    ADD COLUMN platform_supply_usd numeric(20,10) NOT NULL DEFAULT 0,
    ADD CONSTRAINT subsite_sales_funding_split CHECK (
        platform_supply_usd BETWEEN 0 AND supply_cost AND
        platform_retail_usd BETWEEN platform_supply_usd AND retail_cost AND
        retail_cost-platform_retail_usd >= supply_cost-platform_supply_usd
    );

-- The (sale, order) pair is immutable. Recognition is cumulative within each
-- lot to avoid paying out rounding gains on repeated tiny requests. No cash
-- is made withdrawable merely because a payment landed in the wallet.
CREATE TABLE subsite_platform_commissions (
    sale_id bigint NOT NULL REFERENCES subsite_sales(id),
    order_id bigint NOT NULL REFERENCES subsite_platform_lots(order_id),
    retail_usd numeric(20,8) NOT NULL CHECK (retail_usd > 0),
    supply_usd numeric(20,8) NOT NULL CHECK (supply_usd BETWEEN 0 AND retail_usd),
    sales_cny numeric(34,18) NOT NULL CHECK (sales_cny >= 0),
    supply_cny numeric(34,18) NOT NULL CHECK (supply_cny BETWEEN 0 AND sales_cny),
    commission_cny numeric(34,18) GENERATED ALWAYS AS (sales_cny-supply_cny) STORED,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (sale_id,order_id)
);
CREATE INDEX subsite_commissions_order ON subsite_platform_commissions(order_id,sale_id);
