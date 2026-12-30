//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSubsiteOperationsRatesAndLimits(t *testing.T) {
	db, s := storefrontFixture(t)
	r := NewSubsiteRepository(db)
	ctx := context.Background()
	_, err := db.Exec(`UPDATE subsites SET published=true;
		INSERT INTO subsite_customers(site_id,user_id,label) VALUES(1,4,'Main account');
		INSERT INTO user_allowed_groups VALUES(4,1);
		INSERT INTO groups(id,name,subscription_type) VALUES(3,'Plan','subscription')`)
	require.NoError(t, err)
	store, err := s.ResolveStore(ctx, "orion.shops.example.test")
	require.NoError(t, err)
	token, _, err := s.IssueInvite(ctx, 1, "Invitation")
	require.NoError(t, err)
	account, session, err := s.StoreLogin(ctx, store, "orion.shops.example.test", "buyer@example.test", "Test-shop-password", true)
	require.NoError(t, err)
	key, _, err := r.CreateCustomerKey(ctx, account.UserID, account.ID, 1, "shop-key")
	require.NoError(t, err)
	base, err := s.Operations(ctx, 1)
	require.NoError(t, err)
	require.True(t, base.IndependentAllowed)
	require.False(t, base.SupplyLow)
	require.Len(t, base.Groups, 2)
	require.EqualValues(t, 2, base.CustomerCount)
	change := service.SubsiteOperationUpdate{SubsiteControls: base.SubsiteControls, Reason: "  Stop new signups  ",
		Rates: []service.SubsiteSupply{{GroupID: 1, Supply: 1.5}, {GroupID: 3, Supply: 1}}}
	change.RegistrationDisabled = true
	change.DailyLimitUSD = 3.5
	_, err = s.UpdateOperations(ctx, 1, 42, change)
	require.ErrorIs(t, err, service.ErrSubsiteGroupInvalid)
	unchanged, err := s.Operations(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, base, unchanged)
	change.Rates[1].GroupID = 2
	out, err := s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	require.EqualValues(t, 1, out.Revision)
	require.Len(t, out.Logs, 1)
	require.EqualValues(t, 42, out.Logs[0].AdminID)
	require.Equal(t, "Stop new signups", out.Logs[0].Reason)
	require.ElementsMatch(t, []string{"rates", "daily_limit_usd", "registration_disabled"}, out.Logs[0].Changes)
	require.Equal(t, 1.5, out.Rates[0].Retail)
	_, err = s.UpdateOperations(ctx, 1, 44, change)
	require.ErrorIs(t, err, service.ErrSubsiteOperationsConflict)
	_, _, err = s.Join(ctx, 3, token)
	require.ErrorIs(t, err, service.ErrSubsiteInvite)
	_, err = r.(service.StorefrontRepository).NewStoreAccount(ctx, 1, "second@example.test", "hash", "second")
	require.ErrorIs(t, err, service.ErrStorefrontClosed)
	// A stale merchant PUT cannot lift a platform restriction.
	settings, err := s.SaveStore(ctx, 1, service.StoreSettings{Published: true, RegistrationOpen: true})
	require.NoError(t, err)
	require.True(t, settings.RegistrationDisabled)
	require.EqualValues(t, 1, settings.Revision)
	billing, allowed, err := r.CustomerKeyAccess(ctx, key, account.UserID, 1)
	require.NoError(t, err)
	require.True(t, allowed)
	require.Equal(t, 1.5, billing.Retail)
	otherKey, _, err := r.CreateCustomerKey(ctx, account.UserID, account.ID, 2, "additional")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO subsite_sales(site_id,customer_id,api_key_id,request_id,group_id,base_cost,retail_cost,supply_cost,created_at)
		VALUES(1,$1,$2,'yesterday',1,2,10,8,date_trunc('day',now() AT TIME ZONE 'Asia/Shanghai') AT TIME ZONE 'Asia/Shanghai' - interval '1 second'),
		(1,$1,$2,'today',1,1,3.5,2,now())`, account.ID, key)
	require.NoError(t, err)
	out, err = s.Operations(ctx, 1)
	require.NoError(t, err)
	require.True(t, out.DailyLimitReached)
	require.Equal(t, 3.5, out.DailySpentUSD)
	require.Equal(t, 13.5, out.SalesUSD)
	require.Equal(t, 10.0, out.SupplyCostUSD)
	require.Equal(t, 3.5, out.ProfitUSD)
	_, allowed, err = r.CustomerKeyAccess(ctx, key, account.UserID, 1)
	require.NoError(t, err)
	require.False(t, allowed)
	_, _, err = r.CreateCustomerKey(ctx, account.UserID, account.ID, 1, "at-limit")
	require.ErrorIs(t, err, service.ErrSubsiteAccess)
	site, err := s.ResolveStore(ctx, "orion.shops.example.test")
	require.NoError(t, err)
	require.False(t, site.Available)
	require.False(t, site.RegistrationOpen)
	require.True(t, site.RechargeOpen)
	raw, err := json.Marshal(site)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "daily_")
	require.NotContains(t, string(raw), "supply")
	change.Revision = out.Revision
	change.DailyLimitUSD = 0
	change.Rates = change.Rates[1:]
	change.Reason = "Withdraw group 1"
	out, err = s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	_, allowed, err = r.CustomerKeyAccess(ctx, key, account.UserID, 1)
	require.NoError(t, err)
	require.False(t, allowed)
	_, allowed, err = r.CustomerKeyAccess(ctx, otherKey, account.UserID, 2)
	require.NoError(t, err)
	require.True(t, allowed)
	var correct bool
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and((user_id=4 AND group_id=1) OR (user_id=$1 AND group_id=2)) FROM user_allowed_groups`, account.UserID).Scan(&correct))
	require.True(t, correct)
	change.Revision = out.Revision
	change.Paused = true
	change.Reason = "Store paused"
	_, err = s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	_, allowed, err = r.CustomerKeyAccess(ctx, otherKey, account.UserID, 2)
	require.NoError(t, err)
	require.False(t, allowed)
	_, err = s.StoreSession(ctx, 1, "orion.shops.example.test", session)
	require.NoError(t, err)
	other, err := s.ResolveStore(ctx, "lyra.shops.example.test")
	require.NoError(t, err)
	require.True(t, other.Available && other.RechargeOpen && other.RegistrationOpen)
}

func TestSubsiteOperationsCollection(t *testing.T) {
	db, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	order, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-1", "prior", time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	code, err := s.IssueCode(ctx, 1, "8.00")
	require.NoError(t, err)
	change := service.SubsiteOperationUpdate{
		SubsiteControls: service.SubsiteControls{LowSupplyUSD: 25},
		Reason:          "Remove collection permission", Rates: []service.SubsiteSupply{{GroupID: 1, Supply: 1}},
	}
	out, err := s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	require.True(t, out.SupplyLow)
	require.False(t, out.RechargeOpen)
	require.Equal(t, "independent", out.PaymentMode)
	store, err := NewSubsiteRepository(db).(service.StorefrontRepository).ResolveStore(ctx, "orion", "", true)
	require.NoError(t, err)
	require.Empty(t, store.PaymentInstructions)
	require.Empty(t, store.PaymentQRURL)
	require.False(t, store.RechargeOpen)
	require.ErrorIs(t, r.SetPaymentMode(ctx, 1, "independent"), service.ErrSubsiteIndependentDisabled)
	methods, err := r.PaymentMethods(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, methods)
	require.ErrorIs(t, r.SetPaymentChannelEnabled(ctx, 1, "alipay", true), service.ErrSubsiteIndependentDisabled)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-2", "blocked", time.Now().Add(time.Hour), nil)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	_, err = s.SubmitOrder(ctx, 1, 11, "8.00", "1", "receipt")
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	_, err = s.RedeemCode(ctx, 1, 11, code)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	old, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-1", "retry", time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	require.Equal(t, order.ID, old.ID)
	_, err = r.SettlePaymentOrder(ctx, order.Channel.ID, order.Reference, "trade-old", 3015)
	require.NoError(t, err)
	change.Revision = out.Revision
	change.IndependentAllowed = true
	change.RechargeDisabled = true
	change.Reason = "Keep recharge paused"
	out, err = s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	require.False(t, out.RechargeOpen)
	_, err = s.RedeemCode(ctx, 1, 11, code)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	change.Revision = out.Revision
	change.RechargeDisabled = false
	change.Reason = "Resume recharge"
	_, err = s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	_, err = s.RedeemCode(ctx, 1, 11, code)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE subsites SET supply_balance=0 WHERE id=1`)
	require.NoError(t, err)
	_, err = r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-2", "unfunded", time.Now().Add(time.Hour), nil)
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
}

func TestSubsiteOperationsNoActiveGroup(t *testing.T) {
	db, s := storefrontFixture(t)
	ctx := context.Background()
	change := service.SubsiteOperationUpdate{
		SubsiteControls: service.SubsiteControls{Paused: true},
		Reason:          "Pause after group retirement", Rates: []service.SubsiteSupply{},
	}
	_, err := s.UpdateOperations(ctx, 1, 42, change)
	require.ErrorIs(t, err, service.ErrSubsiteGroupInvalid, "cannot remove the last active group")
	_, err = db.Exec(`UPDATE groups SET status='inactive' WHERE id=1`)
	require.NoError(t, err)
	out, err := s.UpdateOperations(ctx, 1, 42, change)
	require.NoError(t, err)
	require.True(t, out.Paused)
	require.Empty(t, out.Rates)
	require.ErrorIs(t, s.SetPaymentMode(ctx, 1, "independent"), service.ErrSubsiteIndependentDisabled)
	_, err = db.Exec(`UPDATE groups SET status='active' WHERE id=1`)
	require.NoError(t, err)
	out, err = s.Operations(ctx, 1)
	require.NoError(t, err)
	require.Len(t, out.Rates, 1)
	require.Equal(t, 1.2, out.Rates[0].Retail)
}
