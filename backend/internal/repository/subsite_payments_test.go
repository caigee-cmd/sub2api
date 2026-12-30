//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func subsitePaymentFixture(t *testing.T) (*sql.DB, *service.SubsiteService, service.SubsitePaymentRepository) {
	t.Helper()
	db, s := commerceFixture(t)
	_, err := db.Exec(`UPDATE subsites SET supply_balance=20`)
	require.NoError(t, err)
	r := NewSubsiteRepository(db).(service.SubsitePaymentRepository)
	ctx := context.Background()
	for _, id := range []int64{1, 2} {

		require.NoError(t, r.SavePaymentChannel(ctx, id, service.SubsitePaymentChannel{
			SiteID: id, Provider: "alipay", MerchantHint: "merchant-id", EncryptedConfig: fmt.Sprintf("sealed-%d", id), Enabled: true,
		}))
	}
	return db, s, r
}

func checkoutPlatformChannel(siteID int64) *service.SubsitePaymentChannel {
	return &service.SubsitePaymentChannel{
		SiteID: siteID, Provider: "alipay", PaymentMode: service.SubsitePaymentPlatform,
		EncryptedConfig: "sealed-platform", PlatformRate: "5", PlatformInstanceID: "15",
	}
}

func TestSubsitePaymentModeSwitch(t *testing.T) {
	db, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	expiry := time.Now().Add(time.Hour)
	ch := checkoutPlatformChannel(1)
	_, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-a", "first", expiry, ch)
	require.ErrorIs(t, err, service.ErrSubsitePaymentModeChanged)
	require.NoError(t, r.SetPaymentMode(ctx, 1, "platform"))
	channels, err := r.PaymentChannels(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, channels)
	methods, err := r.PaymentMethods(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, methods)
	require.ErrorIs(t, r.SavePaymentChannel(ctx, 1, service.SubsitePaymentChannel{
		SiteID: 1, Provider: "alipay", EncryptedConfig: "replacement",
	}), service.ErrSubsiteRechargeUnavailable)
	require.ErrorIs(t, r.SetPaymentChannelEnabled(ctx, 1, "alipay", false), service.ErrSubsiteRechargeUnavailable)
	_, err = s.SubmitOrder(ctx, 1, 11, "30.15", "1", "manual")
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-a", "first", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsitePaymentModeChanged)
	first, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-a", "first", expiry, ch)
	require.NoError(t, err)
	require.Equal(t, "platform", first.PaymentMode)
	require.False(t, first.Channel.Enabled)
	require.Equal(t, ch.PlatformInstanceID, first.Channel.PlatformInstanceID)
	raw, err := json.Marshal(first)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "sealed-platform")
	require.NotContains(t, string(raw), "platform_rate")
	for _, ids := range [][2]int64{{2, 11}, {1, 13}} {
		other, err := r.PaymentByRequest(ctx, ids[0], ids[1], "request-a")
		require.NoError(t, err)
		require.Nil(t, other)
	}

	// Once there is history, switching requires approval. Choosing the
	// current mode again cancels the outstanding change.
	require.NoError(t, s.SetPaymentMode(ctx, 1, "independent"))
	current, pending, _, err := r.OwnerPaymentMode(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "platform", current)
	require.Equal(t, "independent", pending)
	sites, _, err := s.List(ctx)
	require.NoError(t, err)
	require.Equal(t, pending, sites[1].PendingPaymentMode)
	review := service.SubsitePaymentModeReview{PaymentMode: pending, Decision: "approved", PaymentModeRevision: sites[1].PaymentModeRevision}
	require.NoError(t, s.SetPaymentMode(ctx, 1, "platform"))
	_, pending, _, err = r.OwnerPaymentMode(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, pending)
	_, err = s.ReviewPaymentMode(ctx, 1, review)
	require.ErrorIs(t, err, service.ErrSubsitePaymentModeChanged)
	require.NoError(t, s.SetPaymentMode(ctx, 1, "independent"))
	_, err = s.ReviewPaymentMode(ctx, 1, review)
	require.ErrorIs(t, err, service.ErrSubsitePaymentModeChanged, "a withdrawn request stays invalid even after reapplication")
	request, err := s.ByUser(ctx, 1)
	require.NoError(t, err)
	review.PaymentModeRevision = request.PaymentModeRevision
	review.PaymentMode = "platform"
	_, err = s.ReviewPaymentMode(ctx, 1, review)
	require.ErrorIs(t, err, service.ErrSubsitePaymentModeChanged)
	review.PaymentMode, review.Decision = "independent", "rejected"
	rejected, err := s.ReviewPaymentMode(ctx, 1, review)
	require.NoError(t, err)
	require.Empty(t, rejected.PendingPaymentMode)
	require.Equal(t, "platform", rejected.PaymentMode)
	approve := func(mode string) {
		t.Helper()
		require.NoError(t, s.SetPaymentMode(ctx, 1, mode))
		request, err := s.ByUser(ctx, 1)
		require.NoError(t, err)
		in := service.SubsitePaymentModeReview{PaymentMode: mode, PaymentModeRevision: request.PaymentModeRevision, Decision: "approved"}
		require.NoError(t, s.SetPaymentMode(ctx, 1, mode), "a repeated request must retain its revision")
		approved, err := s.ReviewPaymentMode(ctx, 1, in)
		require.NoError(t, err)
		require.Equal(t, mode, approved.PaymentMode)
		require.Empty(t, approved.PendingPaymentMode)
		_, err = s.ReviewPaymentMode(ctx, 1, in)
		require.ErrorIs(t, err, service.ErrSubsitePaymentModeChanged)
	}
	approve("independent")
	channels, err = r.PaymentChannels(ctx, 1)
	require.NoError(t, err)
	require.Len(t, channels, 1)
	require.True(t, channels[0].Enabled)
	require.Equal(t, "merchant-id", channels[0].MerchantHint)
	pinned, err := r.PaymentByRequest(ctx, 1, 11, "request-a")
	require.NoError(t, err)
	require.Equal(t, "sealed-platform", pinned.Channel.EncryptedConfig)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-a", "retry", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteRequestConflict)
	retry, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-a", "retry", expiry, ch)
	require.NoError(t, err)
	require.False(t, retry.Created)
	require.Equal(t, first.ID, retry.ID)
	second, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-b", "second", expiry, nil)
	require.NoError(t, err)
	require.Equal(t, "sealed-1", second.Channel.EncryptedConfig)
	manual, err := s.SubmitOrder(ctx, 1, 13, "30.15", "1", "manual")
	require.NoError(t, err)
	_, err = r.SettlePaymentOrder(ctx, second.Channel.ID, first.Reference, "trade-a", 3015)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	for i := 0; i < 2; i++ {
		_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "trade-a", 3015)
		require.NoError(t, err)
	}
	approve("platform")
	_, err = r.SettlePaymentOrder(ctx, second.Channel.ID, second.Reference, "trade-b", 3015)
	require.NoError(t, err)
	_, err = s.ReviewOrder(ctx, 1, manual.ID, "approved", "")
	require.NoError(t, err)
	var correct bool
	require.NoError(t, db.QueryRow(`SELECT count(*)=1 AND min(order_id)=$1 AND sum(remaining_usd)=5.13
        AND (SELECT balance FROM users WHERE id=3)=10.26 FROM subsite_platform_lots`, first.ID).Scan(&correct))
	require.True(t, correct, "only the platform receipt creates a funded lot")
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Len(t, view.Orders, 3)
	require.Equal(t, "platform", view.Orders[2].PaymentMode)
	require.Equal(t, "independent", view.Orders[1].PaymentMode)
	require.Equal(t, "independent", view.Orders[0].PaymentMode)
	require.Equal(t, "platform", view.PaymentMode)
	wallet, err := s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.Len(t, wallet.Entries, 2)
	require.Equal(t, "platform", wallet.Orders[1].PaymentMode)
}

func TestSubsitePaymentPlatformLimits(t *testing.T) {
	db, _, r := subsitePaymentFixture(t)
	ctx := context.Background()
	_, err := db.Exec(`CREATE TEMP TABLE payment_orders(provider_instance_id text,pay_amount numeric,status text,
     paid_at timestamptz,created_at timestamptz DEFAULT now(),expires_at timestamptz);
     INSERT INTO payment_orders(provider_instance_id,pay_amount,status,paid_at) VALUES
     ('15',2.53,'PAID',now()),('15',500,'PAID',now()-interval '2 days'),('77',700,'PAID',now())`)
	require.NoError(t, err)
	for _, id := range []int64{1, 2} {
		require.NoError(t, r.SetPaymentMode(ctx, id, "platform"))
	}
	create := func(ref string, customerID int64, ch *service.SubsitePaymentChannel) (*service.SubsitePaymentOrder, error) {
		return r.CreatePaymentOrder(ctx, ch.SiteID, customerID, testRecharge(), "alipay", "request-"+ref, ref, time.Now().Add(time.Hour), ch)
	}
	ch := checkoutPlatformChannel(1)
	ch.PlatformRate = "6"
	_, err = create("a", 11, ch)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	ch.PlatformRate = "5"
	ch.InstanceDailyLimit = 32.67
	_, err = create("a", 11, ch)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit, "main-site receipts share the provider allowance")
	ch.InstanceDailyLimit = 62.83
	ch.CustomerDailyLimit = 30.15
	first, err := create("a", 11, ch)
	require.NoError(t, err)
	ch.CustomerDailyLimit = 0
	ch.MaxPendingOrders = 1
	_, err = create("b", 11, ch)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit)
	ch.MaxPendingOrders = 0
	ch.CustomerDailyLimit = 60.29
	_, err = create("b", 11, ch)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit)
	other := checkoutPlatformChannel(2)
	other.InstanceDailyLimit = 62.82
	_, err = create("c", 21, other)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit, "a pending checkout reserves capacity across sites")
	_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "a-paid", 3015)
	require.NoError(t, err)
	_, err = create("b", 11, ch)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit, "settlement must not release today's capacity")
	other.InstanceDailyLimit = 62.83
	_, err = create("c", 21, other)
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM subsite_payment_channels WHERE payment_mode='platform'`).Scan(&count))
	require.Equal(t, 2, count, "denied checkouts must leave no snapshots")
}

func TestSubsitePaymentChannels(t *testing.T) {
	db, _, r := subsitePaymentFixture(t)
	ctx := context.Background()
	ch := service.SubsitePaymentChannel{SiteID: 1, Provider: "wxpay", MerchantHint: "app-1", EncryptedConfig: "sealed-wx"}
	require.ErrorIs(t, r.SavePaymentChannel(ctx, 2, ch), service.ErrSubsiteNotApproved)
	require.ErrorIs(t, r.SavePaymentChannel(ctx, 3, ch), service.ErrSubsiteNotApproved)
	require.NoError(t, r.SavePaymentChannel(ctx, 1, ch))
	channels, err := r.PaymentChannels(ctx, 1)
	require.NoError(t, err)
	require.Len(t, channels, 2)
	require.Equal(t, "app-1", channels[1].MerchantHint)
	require.Empty(t, channels[1].EncryptedConfig)
	require.False(t, channels[1].Enabled)
	methods, err := r.PaymentMethods(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"alipay"}, methods)
	require.ErrorIs(t, r.SetPaymentChannelEnabled(ctx, 2, "wxpay", true), service.ErrSubsiteRechargeUnavailable)
	require.NoError(t, r.SetPaymentChannelEnabled(ctx, 1, "wxpay", true))
	methods, err = r.PaymentMethods(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"alipay", "wxpay"}, methods)
	require.NoError(t, r.SetPaymentChannelEnabled(ctx, 2, "alipay", false))
	methods, err = r.PaymentMethods(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, []string{}, methods)
	// An unsuccessful replacement must not retire the previous version.
	ch.EncryptedConfig = ""
	require.Error(t, r.SavePaymentChannel(ctx, 1, ch))
	order, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "wxpay", "request-wx", "ref-wx", time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	require.Equal(t, "sealed-wx", order.Channel.EncryptedConfig)
	raw, err := json.Marshal(order)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "sealed-wx")
	require.NotContains(t, string(raw), "app-1")
	_, err = db.Exec(`UPDATE subsites SET published=false WHERE id=1`)
	require.NoError(t, err)
	methods, err = r.PaymentMethods(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{}, methods)
}

func TestSubsitePaymentCheckout(t *testing.T) {
	db, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	expiry := time.Now().Add(time.Hour)
	_, err := r.CreatePaymentOrder(ctx, 1, 21, testRecharge(), "alipay", "request-1", "reference-1", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	_, err = r.CreatePaymentOrder(ctx, 1, 12, testRecharge(), "alipay", "request-1", "reference-1", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "wxpay", "request-1", "reference-1", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	order, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-1", "reference-1", expiry, nil)
	require.NoError(t, err)
	require.True(t, order.Created)
	require.Equal(t, "30.15", order.PriceCNY.String())
	require.NotNil(t, order.ExpiresAt)
	var direct bool
	require.NoError(t, db.QueryRow(`SELECT plan_id IS NULL AND plan_name='余额充值' FROM subsite_orders WHERE id=$1`, order.ID).Scan(&direct))
	require.True(t, direct)
	wallet, err := s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.False(t, wallet.Orders[0].CanPay)
	require.NoError(t, r.SetPaymentCheckout(ctx, order.ID, "checkout-a", ""))
	require.NoError(t, r.SetPaymentCheckout(ctx, order.ID, "checkout-a", ""))
	require.ErrorIs(t, r.SetPaymentCheckout(ctx, order.ID, "checkout-b", ""), service.ErrSubsiteOrderConflict)
	wallet, err = s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.True(t, wallet.Orders[0].CanPay)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "wxpay", "request-1", "reference-2", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteRequestConflict)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, service.SubsiteRecharge{PriceCNY: "31", CreditUSD: "5.13"}, "alipay", "request-1", "reference-2", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteRequestConflict)
	_, err = r.CustomerPaymentOrder(ctx, 1, 13, order.ID)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = r.CustomerPaymentOrder(ctx, 2, 11, order.ID)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = r.OwnerPaymentOrder(ctx, 2, order.ID)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = s.ReviewOrder(ctx, 1, order.ID, "approved", "")
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = s.ReviewOrder(ctx, 1, order.ID, "rejected", "invalid")
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = s.SubmitOrder(ctx, 1, 11, "30.15", "1", order.Reference)
	require.ErrorIs(t, err, service.ErrSubsiteReferenceUsed)
	manual, err := s.SubmitOrder(ctx, 1, 11, "30.15", "1", "manual-1")
	require.NoError(t, err)
	_, err = r.PaymentOrderByReference(ctx, manual.Reference)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	require.ErrorIs(t, r.SetPaymentCheckout(ctx, manual.ID, "checkout", ""), service.ErrSubsiteOrderConflict)

	// Re-applying the migration must preserve old manual and online orders.
	migration, err := migrations.FS.ReadFile("259_subsite_payments.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	require.NoError(t, r.SetPaymentChannelEnabled(ctx, 1, "alipay", false))
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-2", "reference-2", expiry, nil)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)

	retry, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-1", "reference-retry", expiry, nil)
	require.NoError(t, err)
	require.False(t, retry.Created)
	require.Equal(t, order.ID, retry.ID)
	require.Equal(t, order.Reference, retry.Reference)
	require.Equal(t, "checkout-a", retry.PayURL)
}

func TestSubsitePaymentSettlement(t *testing.T) {
	db, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	expiry := time.Now().Add(time.Hour)
	first, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-1", "ref-first", expiry, nil)
	require.NoError(t, err)
	other, err := r.CreatePaymentOrder(ctx, 2, 21, testRecharge(), "alipay", "request-1", "ref-other", expiry, nil)
	require.NoError(t, err)
	require.NoError(t, r.SavePaymentChannel(ctx, 1, service.SubsitePaymentChannel{
		SiteID: 1, Provider: "alipay", MerchantHint: "new-merchant", EncryptedConfig: "sealed-next", Enabled: true,
	}))
	second, err := r.CreatePaymentOrder(ctx, 1, 13, testRecharge(), "alipay", "request-1", "ref-second", expiry, nil)
	require.NoError(t, err)
	require.NotEqual(t, first.Channel.ID, second.Channel.ID)
	require.Equal(t, "sealed-next", second.Channel.EncryptedConfig)
	channels, err := r.PaymentChannels(ctx, 1)
	require.NoError(t, err)
	require.Len(t, channels, 1)
	require.Equal(t, second.Channel.ID, channels[0].ID)
	original, err := r.PaymentOrderByReference(ctx, first.Reference)
	require.NoError(t, err)
	require.Equal(t, "sealed-1", original.Channel.EncryptedConfig)
	require.False(t, original.Channel.Enabled)
	for _, id := range []int64{other.Channel.ID, second.Channel.ID} {
		_, err = r.SettlePaymentOrder(ctx, id, first.Reference, "transaction", 3015)
		require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	}
	for _, amt := range []int64{0, 3014, 3016} {
		_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "transaction", amt)
		require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	}
	_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, " ", 3015)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	// Reject the final balance write after the order and ledger have been
	// updated. Reconciliation must be able to process the same transaction.
	_, err = db.Exec(`ALTER TABLE users ADD CONSTRAINT fail_credit CHECK (id<>3 OR balance=0)`)
	require.NoError(t, err)
	_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "transaction", 3015)
	require.Error(t, err)
	wallet, err := s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.Empty(t, wallet.Entries)
	require.Equal(t, "pending", wallet.Orders[0].Status)
	_, err = db.Exec(`ALTER TABLE users DROP CONSTRAINT fail_credit`)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		id, err := r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "transaction", 3015)
		require.NoError(t, err)
		require.Equal(t, int64(3), id)
	}
	_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "another", 3015)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "transaction", 3016)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	require.ErrorIs(t, r.ClosePaymentOrder(ctx, first.Channel.ID, first.Reference, "closed"), service.ErrSubsiteOrderConflict)
	for _, replay := range []*service.SubsitePaymentOrder{second, other} {
		_, err = r.SettlePaymentOrder(ctx, replay.Channel.ID, replay.Reference, "transaction", 3015)
		require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
		pending, err := r.CustomerPaymentOrder(ctx, replay.SiteID, replay.CustomerID, replay.ID)
		require.NoError(t, err)
		require.Equal(t, "pending", pending.Status)
	}
	paid, err := r.OwnerPaymentOrder(ctx, 1, first.ID)
	require.NoError(t, err)
	require.Equal(t, "approved", paid.Status)
	require.Equal(t, "transaction", paid.TradeNo)
	wallet, err = s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.Len(t, wallet.Entries, 1)
	require.Equal(t, "5.13", wallet.Entries[0].Amount.String())
	require.Equal(t, "alipay", wallet.Orders[0].Provider)
	require.NotNil(t, wallet.Orders[0].ExpiresAt)
	require.Empty(t, wallet.Orders[0].TradeNo)
	var balance, others string
	require.NoError(t, db.QueryRow(`SELECT max(balance) FILTER(WHERE id=3),sum(balance) FILTER(WHERE id IN (5,6)) FROM users`).Scan(&balance, &others))
	require.Equal(t, "5.13000000", balance)
	require.Equal(t, "0.00000000", others)
}

func TestSubsitePaymentExpiry(t *testing.T) {
	db, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	create := func(i int) (*service.SubsitePaymentOrder, error) {
		return r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", fmt.Sprintf("request-%d", i), fmt.Sprintf("ref-%d", i), time.Now().Add(time.Hour), nil)
	}
	for i := 1; i <= 5; i++ {
		o, err := create(i)
		require.NoError(t, err)
		if i < 5 {
			require.NoError(t, r.SetPaymentCheckout(ctx, o.ID, "", "payment-qr"))
		}
	}
	_, err := create(6)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit)
	_, err = db.Exec(`UPDATE subsite_orders SET created_at=now()-interval '2 minutes'`)
	require.NoError(t, err)
	last, err := create(6)
	require.NoError(t, err, "only the undelivered checkout should release a slot")
	_, err = create(7)
	require.ErrorIs(t, err, service.ErrSubsiteOrderLimit)
	_, err = db.Exec(`UPDATE subsite_orders SET expires_at=now()-interval '1 minute' WHERE reference='ref-1'`)
	require.NoError(t, err)
	_, err = create(7)
	require.NoError(t, err)
	expired, err := create(1)
	require.NoError(t, err)
	require.False(t, expired.Created)
	require.Equal(t, "pending", expired.Status)
	require.ErrorIs(t, r.SetPaymentCheckout(ctx, expired.ID, "", "payment-qr"), service.ErrSubsiteOrderConflict)
	for i := 0; i < 2; i++ {
		require.NoError(t, r.ClosePaymentOrder(ctx, last.Channel.ID, last.Reference, "provider closed"))
	}
	_, err = r.SettlePaymentOrder(ctx, last.Channel.ID, last.Reference, "transaction", 3015)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	// Local expiry, a customer pause and a disabled site are not proof that a
	// provider payment failed. Late, verified success must still credit once.
	require.NoError(t, s.SetCustomerStatus(ctx, 1, 11, "paused"))
	_, err = db.Exec(`UPDATE subsites SET published=false WHERE id=1`)
	require.NoError(t, err)
	id, err := r.SettlePaymentOrder(ctx, expired.Channel.ID, expired.Reference, "transaction", 3015)
	require.NoError(t, err)
	require.Equal(t, int64(3), id)
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Len(t, view.Entries, 1)
	require.Equal(t, "transaction", view.Orders[len(view.Orders)-1].TradeNo)
}

func TestSubsitePaymentReceiptClaim(t *testing.T) {
	_, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	create := func(ref string) *service.SubsitePaymentOrder {
		o, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-"+ref, ref, time.Now().Add(time.Hour), nil)
		require.NoError(t, err)
		return o
	}
	// A pending claim by another customer cannot block a verified payment.
	first := create("ref-a")
	manual, err := s.SubmitOrder(ctx, 1, 13, "30.15", "1", "Receipt-A")
	require.NoError(t, err)
	_, err = r.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "receipt-a", 3015)
	require.NoError(t, err)
	_, err = s.ReviewOrder(ctx, 1, manual.ID, "approved", "")
	require.ErrorIs(t, err, service.ErrSubsiteReferenceUsed)
	_, err = s.ReviewOrder(ctx, 1, manual.ID, "rejected", "Already paid online")
	require.NoError(t, err, "an unsuccessful approval must leave the manual order reviewable")
	_, err = s.SubmitOrder(ctx, 1, 11, "30.15", "1", "  RECEIPT-A  ")
	require.ErrorIs(t, err, service.ErrSubsiteReferenceUsed)
	_, err = s.SubmitOrder(ctx, 2, 21, "30.15", "1", "receipt-a")
	require.NoError(t, err, "manual claims are local to the merchant")

	// Conversely, a merchant could confirm a receipt before the delayed
	// gateway callback arrives. The callback must not credit it again.
	second := create("ref-b")
	manual, err = s.SubmitOrder(ctx, 1, 11, "30.15", "1", "receipt-b")
	require.NoError(t, err)
	_, err = s.ReviewOrder(ctx, 1, manual.ID, "approved", "")
	require.NoError(t, err)
	_, err = r.SettlePaymentOrder(ctx, second.Channel.ID, second.Reference, "Receipt-B", 3015)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	unchanged, err := r.OwnerPaymentOrder(ctx, 1, second.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", unchanged.Status)
	require.Empty(t, unchanged.TradeNo)
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Len(t, view.Entries, 2)
	for _, entry := range view.Entries {
		require.Equal(t, int64(11), entry.CustomerID)
	}
}
