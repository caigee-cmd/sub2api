package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.SubsiteOperationsRepository = (*subsiteRepository)(nil)

// All expressions use the locked or resolved site "s". The payment mode is
// never rewritten when permission is withdrawn; old receipts keep their owner.
const subsiteRechargeOpen = `NOT s.paused AND NOT s.recharge_disabled
 AND (s.payment_mode='platform' OR (s.independent_allowed AND s.supply_balance>0))`
const subsiteRegistrationOpen = `NOT s.paused AND NOT s.registration_disabled AND s.registration_open`
const subsiteTodaySpent = `COALESCE((SELECT d.retail_usd FROM subsite_daily_sales d WHERE d.site_id=s.id
 AND d.local_day=(now() AT TIME ZONE 'Asia/Shanghai')::date),0)`
const subsiteAPIEnabled = `NOT s.paused AND NOT s.api_disabled
 AND (s.daily_limit_usd=0 OR s.daily_limit_usd>` + subsiteTodaySpent + `)`
const subsiteControlColumns = `s.operations_revision,s.paused,s.registration_disabled,s.recharge_disabled,
 s.api_disabled,s.independent_allowed,s.daily_limit_usd,s.low_supply_usd`
const subsiteStatusColumns = subsiteControlColumns + `,s.supply_balance,
 (s.payment_mode='independent' AND s.low_supply_usd>0 AND s.supply_balance<=s.low_supply_usd),
 ` + subsiteTodaySpent + `,(` + subsiteRechargeOpen + `)`

func controlFields(c *service.SubsiteControls) []any {
	return []any{&c.Revision, &c.Paused, &c.RegistrationDisabled, &c.RechargeDisabled,
		&c.APIDisabled, &c.IndependentAllowed, &c.DailyLimitUSD, &c.LowSupplyUSD}
}

func statusFields(s *service.SubsiteOperationStatus) []any {
	return append(controlFields(&s.SubsiteControls), &s.SupplyBalance, &s.SupplyLow, &s.DailySpentUSD, &s.RechargeOpen)
}

func (r *subsiteRepository) Operations(ctx context.Context, siteID int64) (*service.SubsiteOperations, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return readOperationsAndCommit(ctx, tx, siteID)
}

func readOperationsAndCommit(ctx context.Context, tx *sql.Tx, siteID int64) (*service.SubsiteOperations, error) {
	var out service.SubsiteOperations
	err := tx.QueryRowContext(ctx, `SELECT `+subsiteStatusColumns+`,s.published,s.registration_open,s.payment_mode,s.pending_payment_mode,s.payment_mode_revision,
		(SELECT count(*) FROM subsite_customers WHERE site_id=s.id),
		t.sales,t.cost,t.sales-t.cost FROM subsites s CROSS JOIN LATERAL (
			SELECT COALESCE(sum(retail_cost),0) sales,COALESCE(sum(supply_cost),0) cost
			FROM subsite_sales WHERE site_id=s.id
		) t WHERE s.id=$1 AND s.status='approved'`, siteID).Scan(
		append(statusFields(&out.SubsiteOperationStatus), &out.Published, &out.RegistrationOpen, &out.PaymentMode,
			&out.PendingPaymentMode, &out.PaymentModeRevision, &out.CustomerCount, &out.SalesUSD, &out.SupplyCostUSD, &out.ProfitUSD)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteNotApproved
	}
	if err != nil {
		return nil, err
	}
	out.DailyLimitReached = out.DailyLimitUSD > 0 && out.DailySpentUSD >= out.DailyLimitUSD
	if err = commerceRows(ctx, tx, &out.Groups, `SELECT g.id,g.name FROM groups g WHERE `+eligibleSubsiteGroup+` ORDER BY g.id`); err != nil {
		return nil, err
	}
	if err = commerceRows(ctx, tx, &out.Rates, `SELECT r.group_id,g.name AS group_name,r.supply,r.retail
		FROM subsite_rates r JOIN groups g ON g.id=r.group_id WHERE r.site_id=$1 AND `+eligibleSubsiteGroup+` ORDER BY r.group_id`, siteID); err != nil {
		return nil, err
	}
	if err = commerceRows(ctx, tx, &out.Logs, `SELECT admin_id,revision,reason,changes,created_at
		FROM subsite_operations_log WHERE site_id=$1 ORDER BY revision DESC LIMIT 50`, siteID); err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

// A snapshot includes the actual retail prices, so an automatic price floor
// adjustment can be traced independently of future merchant price edits.
func operationSnapshot(ctx context.Context, tx *sql.Tx, siteID int64) (string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT to_jsonb(snapshot) FROM (
		SELECT s.paused,s.registration_disabled,s.recharge_disabled,s.api_disabled,s.independent_allowed,
		s.daily_limit_usd,s.low_supply_usd,
		(SELECT jsonb_agg(jsonb_build_object('group_id',group_id,'supply',supply,'retail',retail) ORDER BY group_id)
		FROM subsite_rates WHERE site_id=s.id) AS rates
		FROM subsites s WHERE s.id=$1
	) snapshot`, siteID).Scan(&raw)
	return raw, err
}

func (r *subsiteRepository) UpdateOperations(ctx context.Context, siteID, adminID int64, in service.SubsiteOperationUpdate) (*service.SubsiteOperations, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT operations_revision FROM subsites WHERE id=$1 AND status='approved' FOR UPDATE`, siteID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteNotApproved
	}
	if err != nil {
		return nil, err
	}
	if in.Revision != revision {
		return nil, service.ErrSubsiteOperationsConflict
	}
	before, err := operationSnapshot(ctx, tx, siteID)
	if err != nil {
		return nil, err
	}
	if err = replaceSubsiteRates(ctx, tx, siteID, in.Rates); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE subsites SET paused=$2,registration_disabled=$3,recharge_disabled=$4,
		api_disabled=$5,independent_allowed=$6,daily_limit_usd=$7,low_supply_usd=$8,
		operations_revision=operations_revision+1,updated_at=now(),
		pending_payment_mode=CASE WHEN NOT $6 AND pending_payment_mode='independent' THEN '' ELSE pending_payment_mode END,
		payment_mode_revision=payment_mode_revision+CASE WHEN NOT $6 AND pending_payment_mode='independent' THEN 1 ELSE 0 END
		WHERE id=$1`, siteID, in.Paused, in.RegistrationDisabled, in.RechargeDisabled, in.APIDisabled, in.IndependentAllowed, in.DailyLimitUSD, in.LowSupplyUSD)
	if err != nil {
		return nil, err
	}
	after, err := operationSnapshot(ctx, tx, siteID)
	if err != nil {
		return nil, err
	}
	var ratesChanged bool
	err = tx.QueryRowContext(ctx, `INSERT INTO subsite_operations_log(site_id,revision,admin_id,reason,changes,before_settings,after_settings)
		VALUES($1,$2,$3,$4,COALESCE((SELECT jsonb_agg(key ORDER BY key) FROM jsonb_each($5::jsonb)
			WHERE value IS DISTINCT FROM $6::jsonb->key),'[]'::jsonb),$5::jsonb,$6::jsonb)
		RETURNING changes ? 'rates'`,
		siteID, revision+1, adminID, in.Reason, before, after).Scan(&ratesChanged)
	if err != nil {
		return nil, err
	}
	if ratesChanged {
		if _, err = tx.ExecContext(ctx, `UPDATE subsites SET pricing_confirmed=false WHERE id=$1 AND pricing_confirmed`, siteID); err != nil {
			return nil, err
		}
	}
	return readOperationsAndCommit(ctx, tx, siteID)
}

func replaceSubsiteRates(ctx context.Context, tx *sql.Tx, siteID int64, rates []service.SubsiteSupply) error {
	// A disabled/deleted last group must not prevent an emergency pause.
	// In that case preserve any dormant rates until a new group is assigned.
	if len(rates) == 0 {
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subsite_rates r
			JOIN groups g ON g.id=r.group_id WHERE r.site_id=$1 AND `+eligibleSubsiteGroup+`)`, siteID).Scan(&active); err != nil {
			return err
		}
		if active {
			return service.ErrSubsiteGroupInvalid
		}
		return nil
	}
	data, err := json.Marshal(rates)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO subsite_rates(site_id,group_id,supply,retail)
		SELECT $1,g.id,i.supply,i.supply FROM groups g
		JOIN jsonb_to_recordset($2::jsonb) i(group_id bigint,supply numeric) ON g.id=i.group_id
		WHERE `+eligibleSubsiteGroup+` FOR SHARE OF g
		ON CONFLICT (site_id,group_id) DO UPDATE SET supply=EXCLUDED.supply,
			retail=greatest(subsite_rates.retail,EXCLUDED.supply)`, siteID, string(data))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(len(rates)) {
		return service.ErrSubsiteGroupInvalid
	}
	// Only storefront accounts have a dedicated user. Invited customers'
	// personal allowlists must never depend on what the site offers.
	_, err = tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM subsite_rates WHERE site_id=$1 AND group_id NOT IN (
			SELECT group_id FROM jsonb_to_recordset($2::jsonb) i(group_id bigint)
		) RETURNING group_id
	) DELETE FROM user_allowed_groups ug USING removed r,subsite_customers c
		WHERE c.site_id=$1 AND c.email IS NOT NULL AND ug.user_id=c.user_id AND ug.group_id=r.group_id`, siteID, string(data))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_allowed_groups(user_id,group_id)
		SELECT c.user_id,r.group_id FROM subsite_customers c JOIN subsite_rates r ON r.site_id=c.site_id
		WHERE c.site_id=$1 AND c.email IS NOT NULL AND NOT EXISTS(
			SELECT 1 FROM user_allowed_groups ug WHERE ug.user_id=c.user_id AND ug.group_id=r.group_id)
		ON CONFLICT DO NOTHING`, siteID)
	return err
}
