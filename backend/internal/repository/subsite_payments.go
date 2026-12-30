package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.SubsitePaymentRepository = (*subsiteRepository)(nil)

func (r *subsiteRepository) PaymentMode(ctx context.Context, siteID int64) (string, error) {
	var mode string
	err := r.db.QueryRowContext(ctx, `SELECT s.payment_mode FROM subsites s JOIN users u ON u.id=s.user_id
      WHERE s.id=$1 AND s.published AND s.status='approved' AND u.status='active' AND u.deleted_at IS NULL`, siteID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", service.ErrSubsiteAccess
	}
	return mode, err
}

func (r *subsiteRepository) OwnerPaymentMode(ctx context.Context, ownerID int64) (mode, pending string, independentAllowed bool, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT s.payment_mode,s.pending_payment_mode,s.independent_allowed FROM subsites s JOIN users u ON u.id=s.user_id
      WHERE s.user_id=$1 AND s.status='approved' AND u.status='active' AND u.deleted_at IS NULL`, ownerID).Scan(&mode, &pending, &independentAllowed)
	if errors.Is(err, sql.ErrNoRows) {
		err = service.ErrSubsiteNotApproved
	}
	return
}

// The owner lock conflicts with checkout's site share lock. The first order
// and an immediate mode switch can therefore never race past one another.
func (r *subsiteRepository) SetPaymentMode(ctx context.Context, ownerID int64, mode string) error {
	if mode != service.SubsitePaymentPlatform && mode != service.SubsitePaymentIndependent {
		return service.ErrSubsiteInvalid
	}
	return withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		if mode == service.SubsitePaymentIndependent {
			var allowed bool
			// Withdrawing a pending switch never changes the active collector
			// or re-enables checkout after an administrator revoked permission.
			if err := tx.QueryRowContext(ctx, `SELECT independent_allowed OR
				(payment_mode='independent' AND pending_payment_mode='platform')
				FROM subsites WHERE id=$1`, siteID).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return service.ErrSubsiteIndependentDisabled
			}
		}
		_, err := tx.ExecContext(ctx, `WITH history AS (SELECT EXISTS (SELECT 1 FROM subsite_orders WHERE site_id=$1) AS has_orders),
      target AS (SELECT CASE WHEN has_orders THEN payment_mode ELSE $2 END AS current,
          CASE WHEN has_orders AND payment_mode<>$2 THEN $2 ELSE '' END AS pending
          FROM history,subsites WHERE id=$1)
      UPDATE subsites s SET payment_mode=target.current,pending_payment_mode=target.pending,
          payment_mode_revision=payment_mode_revision+1,updated_at=now() FROM target
          WHERE s.id=$1 AND (s.payment_mode,s.pending_payment_mode)<>(target.current,target.pending)`, siteID, mode)
		return err
	})
}

func requireIndependentPayments(ctx context.Context, tx *sql.Tx, siteID int64) error {
	var mode string
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT payment_mode,independent_allowed FROM subsites WHERE id=$1`, siteID).Scan(&mode, &allowed); err != nil {
		return err
	}
	if !allowed {
		return service.ErrSubsiteIndependentDisabled
	}
	if mode != service.SubsitePaymentIndependent {
		return service.ErrSubsiteRechargeUnavailable
	}
	return nil
}

func (r *subsiteRepository) PaymentChannels(ctx context.Context, ownerID int64) ([]service.SubsitePaymentChannel, error) {
	channels := []service.SubsitePaymentChannel{}
	err := withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,provider,merchant_hint,enabled,created_at
            FROM subsite_payment_channels WHERE site_id=$1 AND payment_mode='independent' AND retired_at IS NULL
              AND EXISTS(SELECT 1 FROM subsites WHERE id=$1 AND payment_mode='independent') ORDER BY provider`, siteID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			ch := service.SubsitePaymentChannel{SiteID: siteID, PaymentMode: service.SubsitePaymentIndependent}
			if err := rows.Scan(&ch.ID, &ch.Provider, &ch.MerchantHint, &ch.Enabled, &ch.CreatedAt); err != nil {
				return err
			}
			channels = append(channels, ch)
		}
		return rows.Err()
	})
	return channels, err
}

func (r *subsiteRepository) SavePaymentChannel(ctx context.Context, ownerID int64, ch service.SubsitePaymentChannel) error {
	return withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		if ch.SiteID != siteID {
			return service.ErrSubsiteNotApproved
		}
		if ch.PaymentMode != "" && ch.PaymentMode != service.SubsitePaymentIndependent {
			return service.ErrSubsiteInvalid
		}
		if err := requireIndependentPayments(ctx, tx, siteID); err != nil {
			return err
		}
		// The site lock serializes rotation with new checkouts. Never overwrite
		// config needed for old callbacks, even after this version is disabled.
		_, err := tx.ExecContext(ctx, `UPDATE subsite_payment_channels SET retired_at=now(),enabled=false
            WHERE site_id=$1 AND provider=$2 AND payment_mode='independent' AND retired_at IS NULL`, siteID, ch.Provider)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO subsite_payment_channels(site_id,provider,merchant_hint,encrypted_config,enabled)
            VALUES($1,$2,$3,$4,$5)`, siteID, ch.Provider, ch.MerchantHint, ch.EncryptedConfig, ch.Enabled)
		return err
	})
}

func (r *subsiteRepository) SetPaymentChannelEnabled(ctx context.Context, ownerID int64, provider string, enabled bool) error {
	return withCommerceOwner(ctx, r.db, ownerID, func(tx *sql.Tx, siteID int64) error {
		if err := requireIndependentPayments(ctx, tx, siteID); err != nil {
			return err
		}
		var id int64
		err := tx.QueryRowContext(ctx, `UPDATE subsite_payment_channels SET enabled=$3
            WHERE site_id=$1 AND provider=$2 AND payment_mode='independent' AND retired_at IS NULL RETURNING id`, siteID, provider, enabled).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteRechargeUnavailable
		}
		return err
	})
}

func (r *subsiteRepository) PaymentMethods(ctx context.Context, siteID int64) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT ch.provider FROM subsite_payment_channels ch
        JOIN subsites s ON s.id=ch.site_id JOIN users u ON u.id=s.user_id
        WHERE s.id=$1 AND s.status='approved' AND s.published AND u.deleted_at IS NULL AND u.status='active'
          AND `+subsiteRechargeOpen+`
          AND s.payment_mode='independent' AND ch.payment_mode='independent' AND ch.enabled AND ch.retired_at IS NULL ORDER BY ch.provider`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	methods := []string{}
	for rows.Next() {
		var provider string
		if err := rows.Scan(&provider); err != nil {
			return nil, err
		}
		methods = append(methods, provider)
	}
	return methods, rows.Err()
}

// Only internal checkout and reconciliation paths load the encrypted config.
// Do not filter on current channel state: the pinned version remains valid.
const subsitePaymentSelect = `SELECT o.id,o.site_id,o.customer_id,o.price_cny,o.credit_usd,
    o.reference,o.status,o.created_at,o.reason,o.provider,o.expires_at,COALESCE(o.trade_no,''),o.pay_url,o.qr_code,
    o.payment_mode, COALESCE(o.platform_rate,0),COALESCE(o.platform_instance_id,''),
    ch.id,ch.merchant_hint,ch.encrypted_config,ch.enabled,ch.created_at,
    coalesce((SELECT kind FROM subsite_reversals WHERE order_id=o.id),'')
    FROM subsite_orders o JOIN subsite_payment_channels ch ON ch.id=o.payment_channel_id
      AND ch.provider=o.provider AND ch.site_id=o.site_id AND ch.payment_mode=o.payment_mode `

func scanSubsitePayment(row *sql.Row) (*service.SubsitePaymentOrder, error) {
	var o service.SubsitePaymentOrder
	ch := &o.Channel
	err := row.Scan(&o.ID, &o.SiteID, &o.CustomerID, &o.PriceCNY, &o.CreditUSD,
		&o.Reference, &o.Status, &o.CreatedAt, &o.Reason, &o.Provider, &o.ExpiresAt, &o.TradeNo, &o.PayURL, &o.QRCode,
		&o.PaymentMode, &o.PlatformRate, &ch.PlatformInstanceID,
		&ch.ID, &ch.MerchantHint, &ch.EncryptedConfig, &ch.Enabled, &ch.CreatedAt, &o.Reversal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteOrderConflict
	}
	if err != nil {
		return nil, err
	}
	ch.SiteID, ch.Provider, ch.PaymentMode, ch.PlatformRate = o.SiteID, o.Provider, o.PaymentMode, o.PlatformRate
	return &o, nil
}

func (r *subsiteRepository) OwnerPaymentOrder(ctx context.Context, ownerID, orderID int64) (*service.SubsitePaymentOrder, error) {
	return scanSubsitePayment(r.db.QueryRowContext(ctx, subsitePaymentSelect+`
        JOIN subsites s ON s.id=o.site_id JOIN users u ON u.id=s.user_id
        WHERE s.user_id=$1 AND o.id=$2 AND s.status='approved' AND u.status='active' AND u.deleted_at IS NULL`, ownerID, orderID))
}

func (r *subsiteRepository) CustomerPaymentOrder(ctx context.Context, siteID, customerID, orderID int64) (*service.SubsitePaymentOrder, error) {
	return scanSubsitePayment(r.db.QueryRowContext(ctx, subsitePaymentSelect+`
        JOIN subsites s ON s.id=o.site_id JOIN subsite_customers c ON c.id=o.customer_id AND c.site_id=o.site_id
        JOIN users u ON u.id=c.user_id WHERE o.site_id=$1 AND o.customer_id=$2 AND o.id=$3 AND s.status='approved'
          AND s.published AND c.email IS NOT NULL AND c.status='active' AND u.status='active' AND u.deleted_at IS NULL`, siteID, customerID, orderID))
}

func (r *subsiteRepository) PaymentOrderByReference(ctx context.Context, reference string) (*service.SubsitePaymentOrder, error) {
	return scanSubsitePayment(r.db.QueryRowContext(ctx, subsitePaymentSelect+`WHERE o.reference=$1 AND o.payment_channel_id IS NOT NULL`, reference))
}

// Resolve retries before picking a platform instance or checking current
// settings; the original merchant may have changed since the first request.
func (r *subsiteRepository) PaymentByRequest(ctx context.Context, siteID, customerID int64, requestID string) (*service.SubsitePaymentOrder, error) {
	o, err := scanSubsitePayment(r.db.QueryRowContext(ctx, subsitePaymentSelect+`
       WHERE o.site_id=$1 AND o.customer_id=$2 AND o.payment_request_id=$3`, siteID, customerID, requestID))
	if errors.Is(err, service.ErrSubsiteOrderConflict) {
		return nil, nil
	}
	return o, err
}

// Count both verified receipts and outstanding reservations. The customer row
// is already locked. A second transaction-level lock serializes different
// stores using the same platform provider instance across checkout attempts.
func checkPlatformCheckout(ctx context.Context, tx *sql.Tx, customerID int64, amount service.SubsiteRecharge, ch *service.SubsitePaymentChannel) error {
	price := amount.PriceCNY.String()
	var aboveFloor bool
	err := tx.QueryRowContext(ctx, `SELECT $1::numeric>=$2::numeric*$3::numeric AND $3::numeric>0`,
		price, amount.CreditUSD.String(), ch.PlatformRate.String()).Scan(&aboveFloor)
	if err != nil {
		return err
	}
	if !aboveFloor {
		return service.ErrSubsiteRechargeUnavailable
	}
	const usage = `SELECT COALESCE(sum(price_cny),0) FROM subsite_orders WHERE payment_mode='platform'
       AND ((status='approved' AND reviewed_at>=$2) OR (` + pendingSubsiteCheckout + `)) AND `
	now := time.Now()
	if ch.CustomerDailyLimit > 0 {
		var exceeded bool
		err = tx.QueryRowContext(ctx, `SELECT (`+usage+`customer_id=$1)+$3::numeric>$4::numeric`, customerID, now.UTC().Truncate(24*time.Hour), price, ch.CustomerDailyLimit).Scan(&exceeded)
		if err != nil {
			return err
		}
		if exceeded {
			return service.ErrSubsiteOrderLimit
		}
	}
	exceeded, err := payment.PlatformOrderLimitExceeded(ctx, tx, ch.PlatformInstanceID, price, ch.InstanceDailyLimit)
	if err != nil {
		return err
	}
	if exceeded {
		return service.ErrSubsiteOrderLimit
	}
	return nil
}

func (r *subsiteRepository) CreatePaymentOrder(ctx context.Context, siteID, customerID int64, amount service.SubsiteRecharge, provider, requestID, reference string, expiresAt time.Time, platform *service.SubsitePaymentChannel) (*service.SubsitePaymentOrder, error) {
	var order *service.SubsitePaymentOrder
	err := withCommerceCustomer(ctx, r.db, siteID, customerID, func(tx *sql.Tx, _ int64) error {
		mode := service.SubsitePaymentIndependent
		var maxPending int
		if platform != nil {
			mode = service.SubsitePaymentPlatform
			maxPending = platform.MaxPendingOrders
		}
		// The customer lock serializes concurrent retries. Resolve a prior
		// request before checking availability or applying the pending limit.
		var err error
		order, err = scanSubsitePayment(tx.QueryRowContext(ctx, subsitePaymentSelect+`
            WHERE o.site_id=$1 AND o.customer_id=$2 AND o.payment_request_id=$3`, siteID, customerID, requestID))
		if err == nil {
			if order.Provider != provider || !amount.Matches(order.PriceCNY) || order.PaymentMode != mode {
				return service.ErrSubsiteRequestConflict
			}
			return nil
		}
		if !errors.Is(err, service.ErrSubsiteOrderConflict) {
			return err
		}
		var current string
		var open bool
		if err = tx.QueryRowContext(ctx, `SELECT s.payment_mode,`+subsiteRechargeOpen+` FROM subsites s WHERE s.id=$1`, siteID).Scan(&current, &open); err != nil {
			return err
		}
		if current != mode {
			return service.ErrSubsitePaymentModeChanged
		}
		if !open {
			return service.ErrSubsiteRechargeUnavailable
		}
		if err = checkPendingOrders(ctx, tx, customerID, maxPending); err != nil {
			return err
		}
		var id, snapshotID int64
		var rate, instanceID any
		if platform != nil {
			if platform.SiteID != siteID || platform.Provider != provider || platform.PaymentMode != service.SubsitePaymentPlatform || platform.PlatformInstanceID == "" || platform.EncryptedConfig == "" || platform.PlatformRate == "" {
				return service.ErrSubsitePaymentUnavailable
			}
			// A per-order immutable snapshot never becomes the merchant's current
			// channel. It participates only in this checkout and its later queries.
			if err = checkPlatformCheckout(ctx, tx, customerID, amount, platform); err != nil {
				return err
			}
			rate, instanceID = platform.PlatformRate.String(), platform.PlatformInstanceID
			err = tx.QueryRowContext(ctx, `INSERT INTO subsite_payment_channels
        (site_id,provider,payment_mode,merchant_hint,encrypted_config,enabled,retired_at)
        SELECT id,$2,'platform',$3,$4,false,now() FROM subsites WHERE id=$1 AND payment_mode='platform'
        RETURNING id`, siteID, provider, platform.MerchantHint, platform.EncryptedConfig).Scan(&snapshotID)
			if errors.Is(err, sql.ErrNoRows) {
				return service.ErrSubsiteRechargeUnavailable
			}
			if err != nil {
				return err
			}
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO subsite_orders(site_id,customer_id,price_cny,credit_usd,
            provider,payment_channel_id,payment_request_id,reference,expires_at,payment_mode,platform_rate,platform_instance_id)
            SELECT s.id,$2,$3,$4,ch.provider,ch.id,$6,$7,$8,s.payment_mode,$11,$12
            FROM subsites s JOIN subsite_payment_channels ch ON ch.site_id=s.id JOIN users u ON u.id=s.user_id
            WHERE s.id=$1 AND ch.provider=$5 AND s.payment_mode=$9 AND ch.payment_mode=s.payment_mode
              AND (($9='independent' AND ch.enabled AND ch.retired_at IS NULL)
                OR ($9='platform' AND ch.id=$10))
              AND u.status='active' AND u.deleted_at IS NULL AND $8>now() RETURNING id`,
			siteID, customerID, amount.PriceCNY.String(), amount.CreditUSD.String(), provider, requestID,
			reference, expiresAt, mode, snapshotID, rate, instanceID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubsiteRechargeUnavailable
		}
		if isUniqueViolation(err) {
			return service.ErrSubsiteOrderConflict
		}
		if err != nil {
			return err
		}
		order, err = scanSubsitePayment(tx.QueryRowContext(ctx, subsitePaymentSelect+`WHERE o.id=$1`, id))
		if err == nil {
			order.Created = true
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return order, nil
}

func (r *subsiteRepository) SetPaymentCheckout(ctx context.Context, orderID int64, payURL, qrCode string) error {
	if payURL == "" && qrCode == "" {
		return service.ErrSubsiteOrderConflict
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `UPDATE subsite_orders SET pay_url=$2,qr_code=$3
        WHERE id=$1 AND payment_channel_id IS NOT NULL AND status='pending' AND expires_at>now()
          AND ((pay_url='' AND qr_code='') OR (pay_url=$2 AND qr_code=$3)) RETURNING id`, orderID, payURL, qrCode).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteOrderConflict
	}
	return err
}

// A local expiry alone is not evidence that no payment arrived. Only a
// confirmed terminal response from the pinned provider can close the order.
func (r *subsiteRepository) ClosePaymentOrder(ctx context.Context, channelID int64, reference, reason string) error {
	var id int64
	err := r.db.QueryRowContext(ctx, `UPDATE subsite_orders SET status='rejected',reason=$3,reviewed_at=COALESCE(reviewed_at,now())
        WHERE payment_channel_id=$1 AND reference=$2 AND (status='pending' OR (status='rejected' AND reason=$3)) RETURNING id`,
		channelID, reference, reason).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteOrderConflict
	}
	return err
}

func (r *subsiteRepository) SettlePaymentOrder(ctx context.Context, channelID int64, reference, tradeNo string, amountCents int64) (int64, error) {
	if amountCents <= 0 || strings.TrimSpace(tradeNo) == "" || strings.TrimSpace(tradeNo) != tradeNo || len(tradeNo) > 128 {
		return 0, service.ErrSubsiteOrderConflict
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Payment notification and explicit reconciliation share the same lock.
	// A paused customer or unpublished site may already have paid. Never use
	// the current rate, publication state, or channel to price this credit.
	var orderID, siteID, customerID, userID int64
	var credit json.Number
	var status, mode string
	err = tx.QueryRowContext(ctx, `SELECT o.id,o.site_id,o.customer_id,c.user_id,o.credit_usd,o.status,o.payment_mode
        FROM subsite_orders o JOIN subsites s ON s.id=o.site_id
        JOIN subsite_customers c ON c.id=o.customer_id AND c.site_id=o.site_id AND c.email IS NOT NULL
        WHERE o.payment_channel_id=$1 AND o.reference=$2 AND o.price_cny*100=$3::bigint
          AND (o.status='pending' OR (o.status='approved' AND o.trade_no=$4))
        FOR SHARE OF s FOR UPDATE OF c,o`, channelID, reference, amountCents, tradeNo).
		Scan(&orderID, &siteID, &customerID, &userID, &credit, &status, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrSubsiteOrderConflict
	}
	if err != nil {
		return 0, err
	}
	if status == "pending" {
		_, err = tx.ExecContext(ctx, `UPDATE subsite_orders SET status='approved',trade_no=$2,reviewed_at=now() WHERE id=$1`, orderID, tradeNo)
		if isUniqueViolation(err) {
			return 0, service.ErrSubsiteOrderConflict
		}
		if err != nil {
			return 0, err
		}
		if err = creditSubsiteOrder(ctx, tx, siteID, customerID, userID, orderID, credit); err != nil {
			return 0, err
		}
		if mode == service.SubsitePaymentPlatform {
			if err = creditPlatformLot(ctx, tx, orderID); err != nil {
				return 0, err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return userID, nil
}
