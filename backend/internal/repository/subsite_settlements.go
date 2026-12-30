package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.SubsiteFinanceRepository = (*subsiteRepository)(nil)

// All changes to the amount owed (usage, reversal and payout) take the same
// site lock. Always compute the exact net amount AFTER acquiring that lock.
// Keep fractions for the next payout instead of rounding individual sales.
const subsiteFunds = `WITH earned AS (
    SELECT coalesce(sum(c.sales_cny),0) AS sales,coalesce(sum(c.supply_cny),0) AS supply,
        coalesce(sum(c.commission_cny),0) AS earned
    FROM subsite_sales s JOIN subsite_platform_commissions c ON c.sale_id=s.id WHERE s.site_id=$1
), reversed AS (
    SELECT coalesce(sum(r.commission_cny),0) AS reversed
    FROM subsite_reversals r JOIN subsite_orders o ON o.id=r.order_id WHERE o.site_id=$1
), payouts AS (
    SELECT count(*) AS total,coalesce(sum(amount_cny) FILTER (WHERE status IN ('pending','approved')),0) AS frozen,
        coalesce(sum(amount_cny) FILTER (WHERE status='paid'),0) AS paid
    FROM subsite_payouts WHERE site_id=$1
), funds AS (
    SELECT *,earned-reversed-frozen-paid AS net FROM earned,reversed,payouts
) `

func (r *subsiteRepository) Settlements(ctx context.Context, ownerID, siteID int64, page int) (*service.SubsiteSettlementReport, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if ownerID > 0 {
		siteID, err = ownedSubsite(ctx, tx, ownerID)
		if err != nil {
			return nil, err
		}
	}
	var out service.SubsiteSettlementReport
	out.Page, out.PageSize = page, commercePageSize
	err = tx.QueryRowContext(ctx, subsiteFunds+`SELECT trunc(greatest(net,0),2),frozen,paid,earned,reversed,
	    ceil(greatest(-net,0)*100)/100,total FROM funds
	    WHERE EXISTS(SELECT 1 FROM subsites WHERE id=$1 AND status='approved')`, siteID).
		Scan(&out.AvailableCNY, &out.FrozenCNY, &out.PaidCNY, &out.EarnedCNY, &out.ReversedCNY, &out.DebtCNY, &out.Total)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteNotApproved
	}
	if err != nil {
		return nil, err
	}
	err = commerceRows(ctx, tx, &out.Items, `SELECT id,amount_cny,status,note,reason,proof,created_at,
	    coalesce(rejected_at,approved_at) AS reviewed_at,paid_at FROM subsite_payouts
	    WHERE site_id=$1 ORDER BY (status IN ('pending','approved')) DESC,id DESC LIMIT $2 OFFSET $3`,
		siteID, out.PageSize, (page-1)*out.PageSize)
	if err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

func (r *subsiteRepository) RequestPayout(ctx context.Context, ownerID int64, in service.SubsitePayoutRequest) error {
	return withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT amount_cny=$3 AND note=$4 FROM subsite_payouts
		    WHERE site_id=$1 AND request_id=$2`, siteID, in.RequestID, in.AmountCNY.String(), in.Note).Scan(&same)
		if err == nil {
			if !same {
				return service.ErrSubsiteRequestConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var id int64
		err = tx.QueryRowContext(ctx, subsiteFunds+`INSERT INTO subsite_payouts(site_id,request_id,amount_cny,note)
		    SELECT $1,$2,$3::numeric,$4 FROM funds WHERE net >= $3::numeric RETURNING id`,
			siteID, in.RequestID, in.AmountCNY.String(), in.Note).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteInsufficientBalance
		}
		return err
	})
}

// Administration must remain available for after-sales even when the
// storefront is paused, the owner is inactive, or its channel was retired.
func (r *subsiteRepository) withFinanceSite(ctx context.Context, siteID int64, fn func(*sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM subsites WHERE id=$1 AND status='approved' FOR UPDATE`, siteID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteNotApproved
	}
	if err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *subsiteRepository) ReviewPayout(ctx context.Context, adminID, siteID, id int64, in service.SubsitePayoutReview) error {
	return r.withFinanceSite(ctx, siteID, func(tx *sql.Tx) error {
		var status, reason, proof string
		err := tx.QueryRowContext(ctx, `SELECT status,reason,proof FROM subsite_payouts WHERE site_id=$1 AND id=$2 FOR UPDATE`,
			siteID, id).Scan(&status, &reason, &proof)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsitePayoutConflict
		}
		if err != nil {
			return err
		}
		if status == in.Decision && reason == in.Reason && proof == in.Proof {
			return nil
		}
		switch {
		case status == "pending" && in.Decision == "approved":
			_, err = tx.ExecContext(ctx, `UPDATE subsite_payouts SET status='approved',approved_by=$2,approved_at=now() WHERE id=$1`, id, adminID)
		case (status == "pending" || status == "approved") && in.Decision == "rejected":
			_, err = tx.ExecContext(ctx, `UPDATE subsite_payouts SET status='rejected',rejected_by=$2,rejected_at=now(),reason=$3 WHERE id=$1`, id, adminID, in.Reason)
		case status == "approved" && in.Decision == "paid":
			_, err = tx.ExecContext(ctx, `UPDATE subsite_payouts SET status='paid',paid_by=$2,paid_at=now(),proof=$3 WHERE id=$1`, id, adminID, in.Proof)
			if isUniqueViolation(err) {
				return service.ErrSubsiteProofUsed
			}
		default:
			return service.ErrSubsitePayoutConflict
		}
		return err
	})
}

// A reversal can reduce funds below existing holds. Keep approved requests
// first, then older requests, and reject the unfunded suffix atomically.
func releaseUnfundedPayouts(ctx context.Context, tx *sql.Tx, siteID, adminID, orderID int64) error {
	_, err := tx.ExecContext(ctx, subsiteFunds+`, holds AS (
	    SELECT id,sum(amount_cny) OVER (ORDER BY (status='approved') DESC,id) AS cumulative
	    FROM subsite_payouts WHERE site_id=$1 AND status IN ('pending','approved')
	) UPDATE subsite_payouts p SET status='rejected',rejected_by=$2,rejected_at=now(),
	    reason='订单 #' || $3::text || ' 冲正后可结算佣金不足'
	    FROM holds h,funds f WHERE p.id=h.id AND h.cumulative>f.earned-f.reversed-f.paid`, siteID, adminID, orderID)
	return err
}
