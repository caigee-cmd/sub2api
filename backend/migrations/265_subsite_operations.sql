ALTER TABLE subsites
    ADD COLUMN operations_revision bigint NOT NULL DEFAULT 0 CHECK (operations_revision >= 0),
    ADD COLUMN paused boolean NOT NULL DEFAULT false,
    ADD COLUMN registration_disabled boolean NOT NULL DEFAULT false,
    ADD COLUMN recharge_disabled boolean NOT NULL DEFAULT false,
    ADD COLUMN api_disabled boolean NOT NULL DEFAULT false,
    -- Keep platform collection as the payment default from 261. Permission
    -- to choose a different collector does not change the active mode.
    ADD COLUMN independent_allowed boolean NOT NULL DEFAULT true,
    ADD COLUMN daily_limit_usd numeric(9,2) NOT NULL DEFAULT 0 CHECK (daily_limit_usd BETWEEN 0 AND 1000000),
    ADD COLUMN low_supply_usd numeric(9,2) NOT NULL DEFAULT 10 CHECK (low_supply_usd BETWEEN 0 AND 1000000);

CREATE TABLE subsite_operations_log (
    site_id bigint NOT NULL REFERENCES subsites(id),
    revision bigint NOT NULL,
    admin_id bigint NOT NULL,
    reason varchar(200) NOT NULL CHECK (btrim(reason)<>''),
    changes jsonb NOT NULL,
    before_settings jsonb NOT NULL,
    after_settings jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (site_id,revision)
);

-- Sales are immutable. Keep the daily limit check on the key authentication
-- path to one indexed lookup, even for very busy sites. Insert and rollup
-- commit together; an in-flight request always retains its original pricing.
CREATE TABLE subsite_daily_sales (
    site_id bigint NOT NULL REFERENCES subsites(id),
    local_day date NOT NULL,
    retail_usd numeric(30,10) NOT NULL,
    PRIMARY KEY (site_id,local_day)
);
CREATE FUNCTION record_subsite_daily_sale() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO subsite_daily_sales(site_id,local_day,retail_usd)
        VALUES (NEW.site_id,(NEW.created_at AT TIME ZONE 'Asia/Shanghai')::date,NEW.retail_cost)
        ON CONFLICT (site_id,local_day) DO UPDATE
            SET retail_usd=subsite_daily_sales.retail_usd+EXCLUDED.retail_usd;
    RETURN NEW;
END;
$$;
CREATE TRIGGER subsite_daily_sale_insert AFTER INSERT ON subsite_sales
    FOR EACH ROW EXECUTE FUNCTION record_subsite_daily_sale();
INSERT INTO subsite_daily_sales(site_id,local_day,retail_usd)
    SELECT site_id,(created_at AT TIME ZONE 'Asia/Shanghai')::date,sum(retail_cost)
    FROM subsite_sales
    WHERE created_at >= date_trunc('day',now() AT TIME ZONE 'Asia/Shanghai') AT TIME ZONE 'Asia/Shanghai'
    GROUP BY 1,2;
