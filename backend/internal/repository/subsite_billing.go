package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Called after crediting the customer's wallet in the same locked order
// transaction. A top-up that repays earlier overdraft is not a new pool of
// spendable funds: the old usage has already been accounted for.
func creditPlatformLot(ctx context.Context, tx *sql.Tx, orderID int64) error {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO subsite_platform_lots(order_id,site_id,customer_id,remaining_usd,debt_repaid_usd)
 SELECT o.id,o.site_id,o.customer_id,least(o.credit_usd,free.balance),
        greatest(0,o.credit_usd-free.balance)
 FROM subsite_orders o JOIN subsite_customers c ON c.site_id=o.site_id AND c.id=o.customer_id
 JOIN users u ON u.id=c.user_id
 CROSS JOIN LATERAL (
    SELECT greatest(0,u.balance-coalesce(sum(remaining_usd),0)) AS balance FROM subsite_platform_lots
    WHERE site_id=o.site_id AND customer_id=o.customer_id AND remaining_usd>0
 ) free
 WHERE o.id=$1 AND o.payment_mode='platform' AND o.status='approved' AND o.trade_no IS NOT NULL
 RETURNING id`, orderID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteOrderConflict
	}
	return err
}

// Consume only money whose provider transaction was verified. A merchant
// credit, manual receipt or a mode change cannot create a platform lot.
// Lock before taking the lot snapshot: a competing request or checkout may
// commit while this transaction waits. The user debit runs later in this
// same usage transaction, including the batched settlement path.
func settleSubsiteSale(ctx context.Context, tx *sql.Tx, cmd *service.UsageBillingCommand) error {
	sale := cmd.SubsiteSale
	if sale == nil {
		return nil
	}
	if cmd.SubscriptionID != nil || cmd.SubscriptionCost != 0 || sale.BaseCost < 0 || !(sale.SupplyCost >= 0 && cmd.BalanceCost >= sale.SupplyCost) {
		return service.ErrSubsiteBilling
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT s.id FROM subsites s
 JOIN subsite_customers c ON c.site_id=s.id JOIN subsite_customer_keys k ON k.customer_id=c.id
 WHERE s.id=$1 AND c.id=$2 AND c.user_id=$3 AND c.email IS NOT NULL
   AND k.api_key_id=$4 AND k.group_id=$5 FOR UPDATE OF s`, sale.SiteID, sale.CustomerID, cmd.UserID, cmd.APIKeyID, sale.GroupID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrSubsiteBilling
	}
	if err != nil {
		return err
	}
	// Allocate from the oldest confirmed receipt first. Difference of cumulative
	// totals preserves the exact USD supply split and the full original CNY
	// receipt at the end of each lot. Round CNY only for display or payout.
	_, err = tx.ExecContext(ctx, `WITH lots AS (
   SELECT l.id,l.order_id,l.remaining_usd,o.credit_usd-l.remaining_usd AS spent,
     o.credit_usd,o.price_cny,o.platform_rate,
     sum(l.remaining_usd) OVER (ORDER BY l.id) - l.remaining_usd AS prior
   FROM subsite_platform_lots l JOIN subsite_orders o ON o.id=l.order_id
   WHERE l.site_id=$1 AND l.customer_id=$2 AND l.remaining_usd>0
 ), portions AS (
   SELECT *,least(remaining_usd,$7::numeric-prior) AS amount FROM lots WHERE prior<$7::numeric
 ), splits AS (
   SELECT *,round($8::numeric*(prior+amount)/nullif($7::numeric,0),8)
            -round($8::numeric*prior/nullif($7::numeric,0),8) AS cost,
        trunc(((spent+amount)*price_cny)::numeric(44,22)/credit_usd,18)
            -trunc((spent*price_cny)::numeric(44,22)/credit_usd,18) AS recognized
   FROM portions
 ), sale AS (
   INSERT INTO subsite_sales(site_id,customer_id,api_key_id,request_id,group_id,base_cost,retail_cost,supply_cost,
       platform_retail_usd,platform_supply_usd)
   SELECT $1,$2,$3,$4,$5,$6,$7,$8,coalesce(sum(amount),0),coalesce(sum(cost),0) FROM splits
   RETURNING id,supply_cost-platform_supply_usd AS due
 ), consumed AS (
   UPDATE subsite_platform_lots l SET remaining_usd=l.remaining_usd-t.amount FROM splits t
   WHERE l.id=t.id RETURNING l.order_id,t.amount,t.cost,t.recognized,t.platform_rate
 ), commission AS (
   INSERT INTO subsite_platform_commissions(sale_id,order_id,retail_usd,supply_usd,sales_cny,supply_cny)
   SELECT s.id,c.order_id,c.amount,c.cost,c.recognized,c.cost*c.platform_rate FROM consumed c CROSS JOIN sale s
 ) UPDATE subsites SET supply_balance=supply_balance-sale.due,updated_at=now()
   FROM sale WHERE subsites.id=$1 AND sale.due>0`, sale.SiteID, sale.CustomerID, cmd.APIKeyID, cmd.RequestID, sale.GroupID, sale.BaseCost, cmd.BalanceCost, sale.SupplyCost)
	return err
}

func readPlatformEarnings(ctx context.Context, tx *sql.Tx, siteID int64, out *service.SubsiteCommerce) error {
	return tx.QueryRowContext(ctx, subsiteFunds+`SELECT sales,supply,greatest(0,net),
   (SELECT coalesce(sum(remaining_usd),0) FROM subsite_platform_lots WHERE site_id=$1 AND remaining_usd>0)
   FROM funds`, siteID).
		Scan(&out.PlatformSalesCNY, &out.PlatformSupplyCNY, &out.PendingCommissionCNY, &out.PlatformCreditUSD)
}
