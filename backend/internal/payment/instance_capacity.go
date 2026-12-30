package payment

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/lib/pq"
)

// PendingSubsiteCheckoutSQL covers a live checkout or an order being created.
// A gateway timeout with no link or QR must not reserve capacity indefinitely.
const PendingSubsiteCheckoutSQL = `status='pending' AND (expires_at IS NULL OR (expires_at>now() AND
             (pay_url<>'' OR qr_code<>'' OR created_at>now()-interval '1 minute')))`

// Both the selector and the final admission check use this view of each
// shared instance. Keep the arithmetic in PostgreSQL NUMERIC until routing.
const sharedInstanceTotals = `SELECT i.id, i.platform, i.platform + (
    SELECT COALESCE(sum(pay_amount),0) FROM payment_orders WHERE provider_instance_id=i.id AND
      ((status='PENDING' AND expires_at>now()) OR
       (status IN ('PAID','RECHARGING','COMPLETED') AND
         (paid_at>=$2 OR (paid_at IS NULL AND created_at>=$2))))
  ) AS total FROM (
    SELECT instance.id, (
      SELECT COALESCE(sum(price_cny),0) FROM subsite_orders
       WHERE payment_mode='platform' AND platform_instance_id=instance.id
         AND ((status='approved' AND reviewed_at>=$2) OR (` + PendingSubsiteCheckoutSQL + `))
    ) AS platform FROM unnest($1::text[]) AS instance(id)
  ) i`

// augmentSharedUsage only replaces the main site's historical usage measure
// for instances which actually have live or settled platform orders today.
func (lb *DefaultLoadBalancer) augmentSharedUsage(ctx context.Context, ids []string, day time.Time, usage map[string]float64) error {
	if lb.db.Driver().Dialect() != dialect.Postgres || len(ids) == 0 {
		return nil
	}
	rows, err := lb.db.QueryContext(ctx, `SELECT id,total FROM (`+sharedInstanceTotals+`) u WHERE platform>0`, pq.Array(ids), day)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var total float64
		if err := rows.Scan(&id, &total); err != nil {
			return err
		}
		usage[id] = total
	}
	return rows.Err()
}

type orderTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// The lock must be held by the transaction that creates the order. Re-read
// committed usage in a separate statement after waiting on another checkout.
func instanceLimitExceeded(ctx context.Context, tx orderTx, id, amount string, limit float64, requireShared bool) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('subsite-payment:' || $1::text,0))`, id); err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT (NOT $5::boolean OR platform>0) AND total+$3::numeric>$4::numeric FROM (`+sharedInstanceTotals+`) u`, pq.Array([]string{id}), startOfDay(time.Now()), amount, limit, requireShared)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return false, err
		}
		return false, sql.ErrNoRows
	}
	var over bool
	if err := rows.Scan(&over); err != nil {
		return false, err
	}
	return over, rows.Close()
}

// MainOrderLimitExceeded preserves the main site's original all-candidates
// fallback when no platform checkout is using this instance's allowance.
func MainOrderLimitExceeded(ctx context.Context, tx *dbent.Tx, selected *InstanceSelection, amount float64) (bool, error) {
	if selected == nil || selected.DailyLimit <= 0 || tx.Client().Driver().Dialect() != dialect.Postgres {
		return false, nil
	}
	return instanceLimitExceeded(ctx, tx, selected.InstanceID, strconv.FormatFloat(amount, 'f', -1, 64), selected.DailyLimit, true)
}

// PlatformOrderLimitExceeded checks the first platform order as well: the
// main site may already have used all of the provider's daily capacity.
func PlatformOrderLimitExceeded(ctx context.Context, tx *sql.Tx, id, amount string, limit float64) (bool, error) {
	return instanceLimitExceeded(ctx, tx, id, amount, limit, false)
}
