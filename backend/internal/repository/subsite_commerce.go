package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.SubsiteCommerceRepository = (*subsiteRepository)(nil)

// Re-evaluate the owner inside the same transaction as each change. Taking
// locks in site -> customer -> user order also matches gateway settlement.
func withCommerceOwner(ctx context.Context, db *sql.DB, ownerID int64, fn func(*sql.Tx, int64) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var siteID int64
	err = tx.QueryRowContext(ctx, `SELECT s.id FROM subsites s JOIN users u ON u.id=s.user_id
        WHERE s.user_id=$1 AND s.status='approved' AND u.status='active' AND u.deleted_at IS NULL FOR UPDATE OF s`, ownerID).Scan(&siteID)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteNotApproved
	}
	if err != nil {
		return err
	}
	if err = fn(tx, siteID); err != nil {
		return err
	}
	return tx.Commit()
}

// A legacy invited user owns a personal account. Only storefront accounts
// have a dedicated users row, and only these may receive merchant credits.
func commerceCustomer(ctx context.Context, tx *sql.Tx, siteID, customerID int64, owner bool) (int64, error) {
	var userID int64
	err := tx.QueryRowContext(ctx, `SELECT c.user_id FROM subsite_customers c JOIN users u ON u.id=c.user_id
        WHERE c.site_id=$1 AND c.id=$2 AND c.email IS NOT NULL AND ($3 OR c.status='active')
        AND u.deleted_at IS NULL AND u.status='active' FOR UPDATE OF c`, siteID, customerID, owner).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrSubsiteCustomer
	}
	return userID, err
}

func withCommerceCustomer(ctx context.Context, db *sql.DB, siteID, customerID int64, fn func(*sql.Tx, int64) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM subsites WHERE id=$1 AND status='approved' AND published FOR SHARE`, siteID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteAccess
	}
	if err != nil {
		return err
	}
	userID, err := commerceCustomer(ctx, tx, siteID, customerID, false)
	if err != nil {
		return err
	}
	if err = fn(tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// Both paths hold the customer lock. A provider timeout may leave an order
// without a checkout URL. Keep it reconcilable but release its slot after a
// minute, so a bad merchant configuration cannot indefinitely block checkout.
const pendingSubsiteCheckout = payment.PendingSubsiteCheckoutSQL

func checkPendingOrders(ctx context.Context, tx *sql.Tx, customerID int64, maxPending int) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM subsite_orders WHERE customer_id=$1 AND `+pendingSubsiteCheckout, customerID).Scan(&n); err != nil {
		return err
	}
	if n >= 5 || (maxPending > 0 && n >= maxPending) {
		return service.ErrSubsiteOrderLimit
	}
	return nil
}

func (r *subsiteRepository) SubmitOrder(ctx context.Context, siteID, customerID int64, amount service.SubsiteRecharge, reference string) (*service.SubsiteOrder, error) {
	var order service.SubsiteOrder
	err := withCommerceCustomer(ctx, r.db, siteID, customerID, func(tx *sql.Tx, _ int64) error {
		// An online order's reference is the merchant order number, not the
		// gateway receipt a customer might also enter on the manual form.
		// The approved-receipt unique index handles races at settlement time.
		var credited bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subsite_orders
            WHERE site_id=$1 AND status='approved' AND payment_channel_id IS NOT NULL
              AND lower(COALESCE(trade_no,reference))=lower($2))`, siteID, reference).Scan(&credited); err != nil {
			return err
		}
		if credited {
			return service.ErrSubsiteReferenceUsed
		}
		fields := []any{&order.ID, &order.PriceCNY, &order.CreditUSD, &order.Reference, &order.Status, &order.CreatedAt, &order.Reason, &order.PaymentMode}
		const columns = `id,price_cny,credit_usd,reference,status,created_at,reason,payment_mode`
		err := tx.QueryRowContext(ctx, `SELECT `+columns+`,coalesce((SELECT kind FROM subsite_reversals WHERE order_id=o.id),'')
            FROM subsite_orders o WHERE site_id=$1 AND customer_id=$2
            AND payment_channel_id IS NULL AND lower(reference)=lower($3) AND status<>'rejected'`, siteID, customerID, reference).Scan(append(fields, &order.Reversal)...)
		if err == nil {
			// A repeated receipt retains its original conversion, even if the
			// exchange rate has changed since the customer paid.
			if !amount.Matches(order.PriceCNY) {
				return service.ErrSubsiteReferenceUsed
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err = checkPendingOrders(ctx, tx, customerID, 0); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO subsite_orders(site_id,customer_id,price_cny,credit_usd,reference)
            SELECT s.id,$2,$3,$4,$5 FROM subsites s JOIN users u ON u.id=s.user_id
            WHERE s.id=$1 AND s.payment_mode='independent' AND (s.payment_instructions<>'' OR s.payment_qr_url<>'')
              AND `+subsiteRechargeOpen+`
              AND u.status='active' AND u.deleted_at IS NULL RETURNING `+columns,
			siteID, customerID, amount.PriceCNY.String(), amount.CreditUSD.String(), reference).Scan(fields...)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteRechargeUnavailable
		}
		if isUniqueViolation(err) {
			return service.ErrSubsiteReferenceUsed
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &order, nil
}

// The ledger claim, exact balance mutation and any related order/code or
// supply change commit together. A duplicate ID is only a successful retry
// if its complete meaning matches (including customer, note and amount).
func recordCommerceMovement(ctx context.Context, tx *sql.Tx, siteID, customerID, userID int64, kind string, in service.SubsiteTransfer) error {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO subsite_wallet_entries(site_id,customer_id,kind,request_id,amount,note)
        VALUES($1,NULLIF($2::bigint,0),$3,$4,$5,$6) ON CONFLICT(site_id,kind,request_id) DO NOTHING RETURNING id`,
		siteID, customerID, kind, in.RequestID, in.Amount.String(), in.Note).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		var same bool
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(customer_id,0)=$4 AND amount=$5 AND note=$6 FROM subsite_wallet_entries
            WHERE site_id=$1 AND kind=$2 AND request_id=$3`, siteID, kind, in.RequestID, customerID, in.Amount.String(), in.Note).Scan(&same)
		if err != nil {
			return err
		}
		if !same {
			return service.ErrSubsiteRequestConflict
		}
		return nil
	}
	if err != nil {
		return err
	}
	delta := in.Amount.String()
	if kind == "funding" {
		delta = "-" + delta
	}
	err = tx.QueryRowContext(ctx, `UPDATE users SET balance=balance+$2::numeric,updated_at=now() WHERE id=$1
        AND deleted_at IS NULL AND status='active'
        AND ($2::numeric>0 OR balance+$2::numeric>=COALESCE((
            SELECT sum(remaining_usd) FROM subsite_platform_lots
            WHERE site_id=$3 AND customer_id=$4 AND remaining_usd>0),0))
        RETURNING id`, userID, delta, siteID, customerID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteInsufficientBalance
	}
	if err != nil {
		return err
	}
	if kind == "funding" {
		err = tx.QueryRowContext(ctx, `UPDATE subsites SET supply_balance=supply_balance+$2,updated_at=now() WHERE id=$1 RETURNING id`, siteID, in.Amount.String()).Scan(&id)
	}
	return err
}

func (r *subsiteRepository) Transfer(ctx context.Context, ownerID, customerID int64, in service.SubsiteTransfer) (int64, error) {
	var userID int64
	err := withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		if customerID == 0 {
			userID = ownerID
			return recordCommerceMovement(ctx, tx, siteID, 0, userID, "funding", in)
		}
		var err error
		userID, err = commerceCustomer(ctx, tx, siteID, customerID, true)
		if err != nil {
			return err
		}
		return recordCommerceMovement(ctx, tx, siteID, customerID, userID, "adjustment", in)
	})
	return userID, err
}

func creditSubsiteOrder(ctx context.Context, tx *sql.Tx, siteID, customerID, userID, orderID int64, amount json.Number) error {
	id := strconv.FormatInt(orderID, 10)
	return recordCommerceMovement(ctx, tx, siteID, customerID, userID, "order", service.SubsiteTransfer{RequestID: id, Amount: amount, Note: "#" + id})
}

func (r *subsiteRepository) ReviewOrder(ctx context.Context, ownerID, orderID int64, decision, reason string) (int64, error) {
	var userID int64
	err := withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		var customerID int64
		var status, previousReason string
		var amount json.Number
		err := tx.QueryRowContext(ctx, `SELECT customer_id,status,reason,credit_usd FROM subsite_orders WHERE site_id=$1 AND id=$2 AND payment_channel_id IS NULL FOR UPDATE`, siteID, orderID).Scan(&customerID, &status, &previousReason, &amount)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteOrderConflict
		}
		if err != nil {
			return err
		}
		if status != "pending" && (status != decision || reason != previousReason) {
			return service.ErrSubsiteOrderConflict
		}
		if status == "pending" {
			if _, err = tx.ExecContext(ctx, `UPDATE subsite_orders SET status=$3,reason=$4,reviewed_at=now() WHERE site_id=$1 AND id=$2`, siteID, orderID, decision, reason); err != nil {
				if isUniqueViolation(err) {
					return service.ErrSubsiteReferenceUsed
				}
				return err
			}
		}
		if decision != service.SubsiteApproved {
			return nil
		}
		userID, err = commerceCustomer(ctx, tx, siteID, customerID, true)
		if err != nil {
			return err
		}
		return creditSubsiteOrder(ctx, tx, siteID, customerID, userID, orderID, amount)
	})
	return userID, err
}

func (r *subsiteRepository) IssueCode(ctx context.Context, ownerID int64, amount json.Number, digest []byte, hint string) error {
	return withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		if err := requireSubsiteRecharge(ctx, tx, siteID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO subsite_codes(site_id,digest,hint,amount) VALUES($1,$2,$3,$4)`, siteID, digest, hint, amount.String())
		return err
	})
}

func requireSubsiteRecharge(ctx context.Context, tx *sql.Tx, siteID int64) error {
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT `+subsiteRechargeOpen+` FROM subsites s WHERE s.id=$1`, siteID).Scan(&open); err != nil {
		return err
	}
	if !open {
		return service.ErrSubsiteRechargeUnavailable
	}
	return nil
}

func (r *subsiteRepository) RedeemCode(ctx context.Context, siteID, customerID int64, digest []byte) (json.Number, error) {
	var amount json.Number
	err := withCommerceCustomer(ctx, r.db, siteID, customerID, func(tx *sql.Tx, userID int64) error {
		if err := requireSubsiteRecharge(ctx, tx, siteID); err != nil {
			return err
		}
		var id int64
		var hint string
		err := tx.QueryRowContext(ctx, `UPDATE subsite_codes SET customer_id=$2,redeemed_at=now()
            WHERE site_id=$1 AND digest=$3 AND redeemed_at IS NULL RETURNING id,amount,hint`, siteID, customerID, digest).Scan(&id, &amount, &hint)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteCodeInvalid
		}
		if err != nil {
			return err
		}
		return recordCommerceMovement(ctx, tx, siteID, customerID, userID, "redeem", service.SubsiteTransfer{RequestID: strconv.FormatInt(id, 10), Amount: amount, Note: "••••" + hint})
	})
	return amount, err
}

const commercePageSize = 50

// The projection is explicit: no customer response can inherit a private
// label, a redemption digest or a wholesale amount via struct embedding.
func commerceRows[T any](ctx context.Context, tx *sql.Tx, dst *[]T, statement string, args ...any) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(json_agg(row),'[]') FROM (`+statement+`) AS row`, args...).Scan(&raw); err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func (r *subsiteRepository) Commerce(ctx context.Context, ownerID int64, page int) (*service.SubsiteCommerce, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	siteID, err := ownedSubsite(ctx, tx, ownerID)
	if err != nil {
		return nil, err
	}
	var out service.SubsiteCommerce
	err = tx.QueryRowContext(ctx, `SELECT s.payment_mode,u.balance,s.supply_balance,totals.retail,totals.supply,totals.retail-totals.supply,
        (SELECT count(*) FROM subsite_codes WHERE site_id=s.id)
        FROM subsites s JOIN users u ON u.id=s.user_id CROSS JOIN LATERAL (
          SELECT COALESCE(sum(retail_cost-platform_retail_usd),0) AS retail,
              COALESCE(sum(supply_cost-platform_supply_usd),0) AS supply FROM subsite_sales WHERE site_id=s.id
        ) totals WHERE s.id=$1`, siteID).Scan(&out.PaymentMode, &out.MainBalance, &out.SupplyBalance, &out.RetailCost, &out.SupplyCost, &out.GrossProfit, &out.CodesTotal)
	if err != nil {
		return nil, err
	}
	if err = readPlatformEarnings(ctx, tx, siteID, &out); err != nil {
		return nil, err
	}
	err = commerceRows(ctx, tx, &out.Codes, `SELECT id,hint,amount,customer_id,created_at,redeemed_at,
        CASE WHEN redeemed_at IS NULL THEN 'active' ELSE 'redeemed' END AS status
        FROM subsite_codes WHERE site_id=$1 ORDER BY id DESC LIMIT $2 OFFSET $3`, siteID, commercePageSize, (page-1)*commercePageSize)
	if err != nil {
		return nil, err
	}
	if err = readCommerceWallet(ctx, tx, &out.SubsiteWallet, siteID, 0, page); err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

func (r *subsiteRepository) Wallet(ctx context.Context, siteID, customerID int64, page int) (*service.SubsiteWallet, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT c.id FROM subsite_customers c JOIN subsites s ON s.id=c.site_id JOIN users u ON u.id=c.user_id
        WHERE s.status='approved' AND s.published AND c.status='active' AND c.email IS NOT NULL AND c.site_id=$1 AND c.id=$2
        AND u.deleted_at IS NULL AND u.status='active'`, siteID, customerID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteAccess
	}
	if err != nil {
		return nil, err
	}
	var out service.SubsiteWallet
	if err = readCommerceWallet(ctx, tx, &out, siteID, customerID, page); err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

func readCommerceWallet(ctx context.Context, tx *sql.Tx, out *service.SubsiteWallet, siteID, customerID int64, page int) error {
	offset := (page - 1) * commercePageSize
	const scope = ` WHERE site_id=$1 AND ($2::bigint=0 OR customer_id=$2) `
	const supplyScope = scope + ` AND ($2<>0 OR supply_cost>platform_supply_usd) `
	err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM subsite_orders`+scope+`),
        (SELECT count(*) FROM subsite_wallet_entries`+scope+`)+(SELECT count(*) FROM subsite_sales`+supplyScope+`)`, siteID, customerID).Scan(&out.OrdersTotal, &out.EntriesTotal)
	if err != nil {
		return err
	}
	args := []any{siteID, customerID, commercePageSize, offset}
	err = commerceRows(ctx, tx, &out.Orders, `SELECT o.id,o.price_cny,o.credit_usd,o.reference,o.status,o.created_at,o.reason,
        o.provider,o.payment_mode,o.expires_at,r.kind AS reversal,CASE WHEN $2::bigint=0 THEN o.trade_no END AS trade_no,
        (o.status='pending' AND o.expires_at>now() AND (o.pay_url<>'' OR o.qr_code<>'')) AS can_pay,
        CASE WHEN $2::bigint=0 THEN o.customer_id END AS customer_id,c.label
        FROM subsite_orders o LEFT JOIN subsite_customers c ON $2=0 AND c.id=o.customer_id AND c.site_id=o.site_id
        LEFT JOIN subsite_reversals r ON r.order_id=o.id
        WHERE o.site_id=$1 AND ($2=0 OR o.customer_id=$2)
        ORDER BY ($2=0 AND o.status='pending' AND o.payment_channel_id IS NULL) DESC,o.id DESC LIMIT $3 OFFSET $4`, args...)
	if err != nil {
		return err
	}
	// Sales have negative row IDs to avoid collisions with wallet entry IDs.
	// Limit each source before merging, rather than sorting all sales.
	return commerceRows(ctx, tx, &out.Entries, `WITH events AS (
        (SELECT id,customer_id,kind,amount,note,created_at FROM subsite_wallet_entries`+scope+`
          ORDER BY created_at DESC,id DESC LIMIT ($3::int+$4::int))
        UNION ALL
        (SELECT -id AS id,customer_id,'usage',CASE WHEN $2=0 THEN -(supply_cost-platform_supply_usd) ELSE -retail_cost END,'',created_at
          FROM subsite_sales`+supplyScope+` ORDER BY created_at DESC,subsite_sales.id DESC LIMIT ($3+$4))
    ) SELECT e.id,e.kind,e.amount,e.note,e.created_at,CASE WHEN $2=0 THEN e.customer_id END AS customer_id,c.label
        FROM events e LEFT JOIN subsite_customers c ON $2=0 AND c.id=e.customer_id AND c.site_id=$1
        ORDER BY e.created_at DESC,abs(e.id) DESC,e.id DESC LIMIT $3 OFFSET $4`, args...)
}
