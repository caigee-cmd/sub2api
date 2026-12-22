//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Settings are local to this test; orders, debits and subscriptions use real Postgres transactions.
type walletTestSettings struct {
	service.SettingRepository
	values map[string]string
}

func (r walletTestSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return r.values, nil
}

func TestWalletSubscription(t *testing.T) {
	ctx := context.Background()
	c := integrationEntClient
	suffix := fmt.Sprint(time.Now().UnixNano())
	u := c.User.Create().SetEmail("wallet" + suffix + "@example.com").SetPasswordHash("test").SetBalance(100).SaveX(ctx)
	makePlan := func(name string, price float64) *dbent.SubscriptionPlan {
		g := c.Group.Create().SetName(name + suffix).SetSubscriptionType(service.SubscriptionTypeSubscription).SaveX(ctx)
		return c.SubscriptionPlan.Create().SetGroupID(g.ID).SetPrice(price).SetName(name).SetValidityDays(30).SaveX(ctx)
	}
	plan := makePlan("wallet", 12.66)
	higher := makePlan("upgrade", 20)
	t.Cleanup(func() {
		// These tests exercise committed transactions and cannot use a rollback fixture.
		for _, query := range []string{
			"DELETE FROM payment_audit_logs WHERE order_id IN (SELECT id::text FROM payment_orders WHERE user_id = $1)",
			"DELETE FROM payment_orders WHERE user_id = $1",
			"DELETE FROM user_subscriptions WHERE user_id = $1",
			"DELETE FROM users WHERE id = $1",
		} {
			_, err := integrationDB.ExecContext(ctx, query, u.ID)
			require.NoError(t, err)
		}
		for _, p := range []*dbent.SubscriptionPlan{plan, higher} {
			require.NoError(t, c.SubscriptionPlan.DeleteOneID(p.ID).Exec(ctx))
			_, err := integrationDB.ExecContext(ctx, "DELETE FROM groups WHERE id = $1", p.GroupID)
			require.NoError(t, err)
		}
	})
	settings := walletTestSettings{values: map[string]string{
		service.SettingPaymentEnabled:           "true",
		service.SettingSubscriptionUSDToCNYRate: "7.2",
		service.SettingBalanceRechargeMult:      "0.5",
		service.SettingRechargeFeeRate:          "8",
		service.SettingRechargeBonusEnabled:     "true",
		service.SettingRechargeBonusPercent:     "50",
	}}
	cfg := service.NewPaymentConfigService(c, settings, nil)
	groups := NewGroupRepository(c, integrationDB)
	subs := NewUserSubscriptionRepository(c)
	subSvc := service.NewSubscriptionService(groups, subs, nil, c, nil, cfg)
	svc := service.NewPaymentService(c, nil, nil, nil, subSvc, cfg, NewUserRepository(c, integrationDB), groups, nil)
	req := service.CreateOrderRequest{UserID: u.ID, PaymentType: "wallet", OrderType: "subscription", PlanID: plan.ID, WalletRequestID: "11111111111111111111111111111111"}
	_, err := svc.WalletQuote(ctx, req)
	require.Error(t, err)
	settings.values[service.SettingWalletSubscriptionEnabled] = "true"
	q, err := svc.WalletQuote(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 45.58, q.WalletAmount)
	req.Amount, req.WalletAmount = q.Amount, q.WalletAmount
	bad := req
	bad.WalletAmount = 1
	_, err = svc.CreateOrder(ctx, bad)
	require.Error(t, err)
	bad = req
	bad.OrderType = "balance"
	_, err = svc.CreateOrder(ctx, bad)
	require.Error(t, err)
	// Force a failure after the debit and order write, at the point of granting access.
	broken := service.NewSubscriptionService(groups, failingWalletSubs{subs}, nil, c, nil, cfg)
	failed := service.NewPaymentService(c, nil, nil, nil, broken, cfg, NewUserRepository(c, integrationDB), groups, nil)
	_, err = failed.CreateOrder(ctx, req)
	require.ErrorContains(t, err, "simulated grant failure")
	require.Equal(t, 100.0, c.User.GetX(ctx, u.ID).Balance)
	require.Zero(t, c.PaymentOrder.Query().Where(paymentorder.UserID(u.ID)).CountX(ctx))
	var wg sync.WaitGroup
	var results [2]*service.CreateOrderResponse
	var errs [2]error
	for i := range results {
		wg.Add(1)
		go func() { defer wg.Done(); results[i], errs[i] = svc.CreateOrder(ctx, req) }()
	}
	wg.Wait()
	for _, e := range errs {
		require.NoError(t, e)
	}
	require.Equal(t, results[0].OrderID, results[1].OrderID)
	require.Equal(t, "COMPLETED", results[0].Status)
	require.Equal(t, 54.42, c.User.GetX(ctx, u.ID).Balance)
	sub, err := subs.GetByUserIDAndGroupID(ctx, u.ID, plan.GroupID)
	require.NoError(t, err)
	// Only one renewal can fit the remaining balance, even with distinct request IDs.
	for i := range results {
		renew := req
		renew.WalletRequestID = fmt.Sprintf("%032x", i+2)
		wg.Add(1)
		go func() { defer wg.Done(); results[i], errs[i] = svc.CreateOrder(ctx, renew) }()
	}
	wg.Wait()
	require.NotEqual(t, errs[0] == nil, errs[1] == nil)
	renewed := results[0]
	if errs[0] != nil {
		renewed = results[1]
	}
	require.Equal(t, 2, c.PaymentOrder.Query().Where(paymentorder.UserID(u.ID)).CountX(ctx))
	after, err := subs.GetByID(ctx, sub.ID)
	require.NoError(t, err)
	require.True(t, sub.ExpiresAt.AddDate(0, 0, 30).Equal(after.ExpiresAt))
	req.WalletRequestID = "33333333333333333333333333333333"
	_, err = svc.CreateOrder(ctx, req)
	require.Error(t, err)
	require.Equal(t, 8.84, c.User.GetX(ctx, u.ID).Balance)
	_, _, err = svc.PrepareRefund(ctx, renewed.OrderID, 1, "partial", false, true)
	require.Error(t, err)
	settings.values[service.SettingBalanceRechargeMult] = "2"
	refund, warning, err := svc.PrepareRefund(ctx, renewed.OrderID, req.Amount, "test", false, true)
	require.NoError(t, err)
	require.Nil(t, warning)
	_, err = svc.ExecuteRefund(ctx, refund)
	require.NoError(t, err)
	_, err = svc.ExecuteRefund(ctx, refund)
	require.Error(t, err)
	require.Equal(t, 54.42, c.User.GetX(ctx, u.ID).Balance)
	settings.values[service.SettingBalanceRechargeMult] = "0.5"
	req.PlanID = higher.ID
	req.UpgradeFromSubscriptionID = &sub.ID
	q, err = svc.WalletQuote(ctx, req)
	require.NoError(t, err)
	require.Less(t, q.Amount, higher.Price)
	req.Amount, req.WalletAmount = q.Amount, q.WalletAmount
	upgrade, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	replay, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	require.Equal(t, upgrade.OrderID, replay.OrderID)
	_, err = subs.GetByID(ctx, sub.ID)
	require.ErrorIs(t, err, service.ErrSubscriptionNotFound)
	_, err = subs.GetActiveByUserIDAndGroupID(ctx, u.ID, higher.GroupID)
	require.NoError(t, err)
	require.InDelta(t, 54.42-q.WalletAmount, c.User.GetX(ctx, u.ID).Balance, 0.0001)
}

type failingWalletSubs struct {
	service.UserSubscriptionRepository
}

func (failingWalletSubs) Create(context.Context, *service.UserSubscription) error {
	return fmt.Errorf("simulated grant failure")
}
