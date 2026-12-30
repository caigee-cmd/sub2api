package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *subsiteRepository) AdminPaymentOrder(ctx context.Context, siteID, orderID int64) (*service.SubsitePaymentOrder, error) {
	return scanSubsitePayment(r.db.QueryRowContext(ctx, subsitePaymentSelect+`
	    WHERE o.site_id=$1 AND o.id=$2`, siteID, orderID))
}

const abnormalSubsitePayment = `(o.status='pending' AND o.payment_channel_id IS NOT NULL AND
    (o.expires_at<=now() OR (o.pay_url='' AND o.qr_code='' AND o.created_at<=now()-interval '1 minute')))`

func (r *subsiteRepository) AdminOrders(ctx context.Context, siteID int64, page int, filter, search string) (*service.SubsiteFinancePage[service.SubsiteAdminOrder], error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	const scope = ` FROM subsite_orders o LEFT JOIN subsite_reversals r ON r.order_id=o.id
	    JOIN subsite_customers c ON c.id=o.customer_id AND c.site_id=o.site_id AND c.email IS NOT NULL
	    WHERE o.site_id=$1 AND ($2='all' OR ($2='pending' AND o.status='pending')
	        OR ($2='abnormal' AND ` + abnormalSubsitePayment + `) OR ($2='reversed' AND r.order_id IS NOT NULL))
	    AND ($3='' OR o.id::text=ltrim($3,'#') OR strpos(lower(o.reference),lower($3))>0 OR strpos(lower(o.trade_no),lower($3))>0)`
	out := service.SubsiteFinancePage[service.SubsiteAdminOrder]{Page: page, PageSize: commercePageSize}
	if err = tx.QueryRowContext(ctx, `SELECT count(*)`+scope, siteID, filter, search).Scan(&out.Total); err != nil {
		return nil, err
	}
	err = commerceRows(ctx, tx, &out.Items, `SELECT o.id,o.customer_id,c.label,o.price_cny,o.credit_usd,o.reference,
	    o.status,o.created_at,o.reason,o.provider,o.payment_mode,o.expires_at,o.trade_no,
	    `+abnormalSubsitePayment+` AS abnormal,r.kind AS reversal,r.created_at AS reversed_at,
	    r.proof AS reversal_proof,r.reason AS reversal_reason,r.commission_cny AS reversed_commission_cny`+scope+`
	    ORDER BY o.id DESC LIMIT $4 OFFSET $5`, siteID, filter, search, out.PageSize, (page-1)*out.PageSize)
	if err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

// This records an already confirmed external event. The customer's original
// top-up is fully debited, even if already spent. Do not touch other lots,
// give back consumed wholesale resources or reopen the original receipt.
func (r *subsiteRepository) ReverseOrder(ctx context.Context, adminID, siteID, orderID int64, in service.SubsiteReversal) (int64, error) {
	var userID int64
	err := r.withFinanceSite(ctx, siteID, func(tx *sql.Tx) error {
		var mode, kind, proof, reason string
		err := tx.QueryRowContext(ctx, `SELECT c.user_id,o.payment_mode,coalesce(r.kind,''),coalesce(r.proof,''),coalesce(r.reason,'')
		    FROM subsite_orders o JOIN subsite_customers c ON c.id=o.customer_id AND c.site_id=o.site_id
		    LEFT JOIN subsite_reversals r ON r.order_id=o.id
		    WHERE o.site_id=$1 AND o.id=$2 AND o.status='approved' AND c.email IS NOT NULL FOR UPDATE OF o,c`,
			siteID, orderID).Scan(&userID, &mode, &kind, &proof, &reason)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteReversalConflict
		}
		if err != nil {
			return err
		}
		if kind != "" {
			if kind == in.Kind && proof == in.Proof && reason == in.Reason {
				return nil
			}
			return service.ErrSubsiteReversalConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO subsite_reversals(order_id,kind,proof,reason,commission_cny,admin_id)
		    SELECT $1,$2,$3,$4,coalesce(sum(commission_cny),0),$5 FROM subsite_platform_commissions WHERE order_id=$1`,
			orderID, in.Kind, in.Proof, in.Reason, adminID)
		if isUniqueViolation(err) {
			return service.ErrSubsiteProofUsed
		}
		if err != nil {
			return err
		}
		if mode == service.SubsitePaymentPlatform {
			var id int64
			err = tx.QueryRowContext(ctx, `UPDATE subsite_platform_lots SET remaining_usd=0
			    WHERE site_id=$1 AND order_id=$2 RETURNING id`, siteID, orderID).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return service.ErrSubsiteReversalConflict
			}
			if err != nil {
				return err
			}
			if err = releaseUnfundedPayouts(ctx, tx, siteID, adminID, orderID); err != nil {
				return err
			}
		}
		var id int64
		err = tx.QueryRowContext(ctx, `WITH debit AS (
		    INSERT INTO subsite_wallet_entries(site_id,customer_id,kind,request_id,amount,note)
		    SELECT site_id,customer_id,$3,id::text,-credit_usd,'#'||id::text FROM subsite_orders
		    WHERE id=$1 AND site_id=$2 RETURNING amount
		) UPDATE users u SET balance=u.balance+d.amount,updated_at=now() FROM debit d
		    WHERE u.id=$4 AND u.deleted_at IS NULL RETURNING u.id`, orderID, siteID, in.Kind, userID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteCustomer
		}
		return err
	})
	return userID, err
}
