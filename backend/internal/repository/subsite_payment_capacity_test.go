//go:build unit

package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestSubsitePaymentSharedCapacity(t *testing.T) {
	db, _, repo := subsitePaymentFixture(t)
	ctx := context.Background()
	_, err := db.Exec(`CREATE TEMP TABLE payment_orders(provider_instance_id text,pay_amount numeric,status text,
     paid_at timestamptz,created_at timestamptz DEFAULT now(),expires_at timestamptz);
     INSERT INTO payment_orders(provider_instance_id,pay_amount,status,paid_at) VALUES
      ('15',10.01,'PAID',now()),('16',20,'PAID',now());
     CREATE TEMP TABLE payment_provider_instances(id bigint PRIMARY KEY,provider_key text DEFAULT 'alipay',name text DEFAULT 'test',
       config text DEFAULT '{}',supported_types text DEFAULT 'alipay',enabled boolean DEFAULT true,payment_mode text DEFAULT 'redirect',
       sort_order int DEFAULT 0,limits text DEFAULT '{"alipay":{"dailyLimit":100}}',refund_enabled boolean DEFAULT false,
       allow_user_refund boolean DEFAULT false,created_at timestamptz DEFAULT now(),updated_at timestamptz DEFAULT now());
     INSERT INTO payment_provider_instances(id) VALUES(15),(16)`)
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	lb := payment.NewDefaultLoadBalancer(client, nil)
	pick := func() *payment.InstanceSelection {
		t.Helper()
		sel, err := lb.SelectInstance(ctx, "alipay", "alipay", payment.StrategyLeastAmount, 59.85)
		require.NoError(t, err)
		return sel
	}
	selected := pick()
	require.Equal(t, "15", selected.InstanceID)
	require.NoError(t, repo.SetPaymentMode(ctx, 1, "platform"))
	ch := checkoutPlatformChannel(1)
	ch.InstanceDailyLimit = 100
	order, err := repo.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "new-platform-order", "checkout", time.Now().Add(time.Hour), ch)
	require.NoError(t, err)
	alternate := pick()
	require.Equal(t, "16", alternate.InstanceID, "new checkouts see the platform reservation")
	// The first main-site selection is stale. Enforce the combined amount
	// in the actual Ent transaction before saving its checkout.
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer tx.Rollback()
	check := func(ch *payment.InstanceSelection, price float64, exceeded bool) {
		t.Helper()
		over, err := payment.MainOrderLimitExceeded(ctx, tx, ch, price)
		require.NoError(t, err)
		require.Equal(t, exceeded, over)
	}
	check(selected, 59.85, true)
	check(selected, 59.84, false)
	check(alternate, 81, false) // no platform orders: retain main site's original fallback
	// A platform order in another connection must wait on the same instance
	// before it reads capacity, even before the main checkout is inserted.
	peer, err := sql.Open("postgres", os.Getenv("SUBSITE_TEST_DSN"))
	require.NoError(t, err)
	defer peer.Close()
	other, err := peer.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer other.Rollback()
	_, err = other.ExecContext(ctx, `SET LOCAL lock_timeout='100ms'`)
	require.NoError(t, err)
	_, err = payment.PlatformOrderLimitExceeded(ctx, other, "15", "1", 100)
	var pg *pq.Error
	require.ErrorAs(t, err, &pg)
	require.Equal(t, pq.ErrorCode("55P03"), pg.Code)
	require.NoError(t, tx.Rollback())
	_, err = repo.SettlePaymentOrder(ctx, order.Channel.ID, order.Reference, "trade-15", 3015)
	require.NoError(t, err)
	require.Equal(t, "16", pick().InstanceID, "confirmed receipts retain their provider capacity")
}
