//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestSubsiteBillingTransaction(t *testing.T) {
	db := subsiteCustomerDB(t)
	for _, name := range []string{"071_add_usage_billing_dedup.sql", "073_add_usage_billing_dedup_archive.sql"} {
		migration, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.Exec(string(migration))
		require.NoError(t, err)
	}
	ctx := context.Background()
	repo := NewSubsiteRepository(db)
	billing := NewUsageBillingRepository(nil, db)
	exec := func(query string) {
		t.Helper()
		_, err := db.Exec(query)
		require.NoError(t, err)
	}
	exec(`INSERT INTO subsite_customers(id,site_id,user_id,label,email,password_hash)
		VALUES (11,1,3,'Orion buyer','me@shop.test','test');
		UPDATE users SET balance=100 WHERE id=3;
		UPDATE subsites SET supply_balance=20, custom_domain='unverified.shop.test' WHERE id=1;
		UPDATE subsite_rates SET supply=0.8, retail=1.5 WHERE site_id=1;`)
	_, _, err := repo.CreateCustomerKey(ctx, 3, 11, 1, "unpublished")
	require.ErrorIs(t, err, service.ErrSubsiteAccess)
	exec(`UPDATE subsites SET published=true WHERE id=1`)
	id, _, err := repo.CreateCustomerKey(ctx, 3, 11, 1, "sk-site.test")
	require.NoError(t, err)
	access := func() *service.SubsiteKeyBilling {
		t.Helper()
		site, ok, err := repo.CustomerKeyAccess(ctx, id, 3, 1)
		require.NoError(t, err)
		require.True(t, ok)
		require.NotNil(t, site)
		return site
	}
	entry := access()
	require.Equal(t, 1.5, entry.Retail)
	require.Equal(t, 0.8, entry.Supply)
	require.Empty(t, entry.CustomDomain)
	exec(`UPDATE subsites SET domain_verified_at=now() WHERE id=1`)
	require.Equal(t, "unverified.shop.test", access().CustomDomain)
	order := func(request string) *service.UsageBillingCommand {
		return &service.UsageBillingCommand{RequestID: request, APIKeyID: id, UserID: 3, BalanceCost: 15,
			SubsiteSale: &service.SubsiteSale{SiteID: entry.SiteID, CustomerID: entry.CustomerID, GroupID: entry.GroupID, BaseCost: 10, SupplyCost: 8}}
	}
	check := func(customer, supply float64, count int) {
		t.Helper()
		site := access()
		require.Equal(t, customer, site.CustomerBalance)
		require.Equal(t, supply, site.SupplyBalance)
		var sales int
		var profit float64
		require.NoError(t, db.QueryRow(`SELECT count(*),COALESCE(sum(retail_cost-supply_cost),0) FROM subsite_sales WHERE site_id=1 AND customer_id=11`).Scan(&sales, &profit))
		require.Equal(t, count, sales)
		require.Equal(t, 7*float64(count), profit)
	}
	result, err := billing.Apply(ctx, order("one"))
	require.NoError(t, err)
	require.True(t, result.Applied)
	check(85, 12, 1)
	result, err = billing.Apply(ctx, order("one"))
	require.NoError(t, err)
	require.False(t, result.Applied)
	conflict := order("one")
	conflict.SubsiteSale.SupplyCost = 7
	_, err = billing.Apply(ctx, conflict)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	foreign := order("foreign")
	foreign.SubsiteSale.SiteID = 2
	_, err = billing.ApplyBatch(ctx, []*service.UsageBillingCommand{order("two"), foreign})
	require.ErrorIs(t, err, service.ErrSubsiteBilling)
	check(85, 12, 1)
	exec(`UPDATE users SET deleted_at=now() WHERE id=3`)
	_, err = billing.Apply(ctx, order("two"))
	require.ErrorIs(t, err, service.ErrUserNotFound)
	exec(`UPDATE users SET deleted_at=NULL WHERE id=3`)
	check(85, 12, 1)
	// A price edit after admission must not reprice completed in-flight work.
	exec(`UPDATE subsite_rates SET retail=2 WHERE site_id=1`)
	out, err := billing.ApplyBatch(ctx, []*service.UsageBillingCommand{order("one"), order("two"), order("three")})
	require.NoError(t, err)
	require.Len(t, out, 3)
	require.False(t, out[0].Result.Applied)
	require.True(t, out[1].Result.Applied)
	require.True(t, out[2].Result.Applied)
	check(55, -4, 3)
	require.Equal(t, float64(2), access().Retail)
	exec(`UPDATE subsites SET published=false WHERE id=1`)
	_, active, err := repo.CustomerKeyAccess(ctx, id, 3, 1)
	require.NoError(t, err)
	require.False(t, active)
}

func TestSubsitePlatformLedger(t *testing.T) {
	db := subsiteCustomerDB(t)
	ctx := context.Background()
	for _, name := range []string{"071_add_usage_billing_dedup.sql", "073_add_usage_billing_dedup_archive.sql"} {
		migration, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.Exec(string(migration))
		require.NoError(t, err)
	}
	_, err := db.Exec(`UPDATE subsites SET published=true WHERE id=1;
   INSERT INTO subsite_customers(id,site_id,user_id,label,email,password_hash)
   VALUES (11,1,3,'Customer','customer@example.test','test');
   UPDATE users SET balance=20 WHERE id=3;
   UPDATE subsite_rates SET supply=0.6, retail=1 WHERE site_id=1;`)
	require.NoError(t, err)
	repo := NewSubsiteRepository(db)
	paymentRepo := repo.(service.SubsitePaymentRepository)
	billing := NewUsageBillingRepository(nil, db)
	sales := repo.(service.SubsiteCommerceRepository)
	key, _, err := repo.CreateCustomerKey(ctx, 3, 11, 1, "sk-shop")
	require.NoError(t, err)
	usage := func(request string, amount, supply float64) *service.UsageBillingCommand {
		return &service.UsageBillingCommand{RequestID: request, APIKeyID: key, UserID: 3, BalanceCost: amount,
			SubsiteSale: &service.SubsiteSale{SiteID: 1, CustomerID: 11, GroupID: 1, BaseCost: amount, SupplyCost: supply}}
	}
	pay := func(amount service.SubsiteRecharge, ref string, rate json.Number, fen int64) {
		t.Helper()
		snapshot := &service.SubsitePaymentChannel{SiteID: 1, Provider: "alipay", PaymentMode: service.SubsitePaymentPlatform,
			EncryptedConfig: "sealed", PlatformRate: rate, PlatformInstanceID: "1"}
		o, err := paymentRepo.CreatePaymentOrder(ctx, 1, 11, amount, snapshot.Provider, "request-"+ref, ref, time.Now().Add(time.Hour), snapshot)
		require.NoError(t, err)
		for i := 0; i < 2; i++ {
			_, err = paymentRepo.SettlePaymentOrder(ctx, o.Channel.ID, ref, "trade-"+ref, fen)
			require.NoError(t, err)
		}
	}
	check := func(credit, supply, paid, cost, earned float64) {
		t.Helper()
		view, err := sales.Commerce(ctx, 1, 1)
		require.NoError(t, err)
		for _, expect := range []struct {
			field json.Number
			value float64
		}{
			{view.PlatformCreditUSD, credit}, {view.SupplyBalance, supply}, {view.PlatformSalesCNY, paid},
			{view.PlatformSupplyCNY, cost}, {view.PendingCommissionCNY, earned},
		} {
			n, err := expect.field.Float64()
			require.NoError(t, err)
			require.Equal(t, expect.value, n)
		}
		site, ok, err := repo.CustomerKeyAccess(ctx, key, 3, 1)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, credit, site.PlatformBalance)
	}
	pay(service.SubsiteRecharge{PriceCNY: "30", CreditUSD: "3"}, "first", "8", 3000)
	pay(service.SubsiteRecharge{PriceCNY: "70", CreditUSD: "10"}, "second", "7", 7000)
	check(13, 0, 0, 0, 0)
	// Protect verified credit even when the shop switches to independent collection.
	_, err = db.Exec(`UPDATE subsites SET payment_mode='independent' WHERE id=1`)
	require.NoError(t, err)
	_, err = sales.Transfer(ctx, 1, 11, service.SubsiteTransfer{Amount: "-20.01", RequestID: "adjust-123", Note: "touches protected credit"})
	require.ErrorIs(t, err, service.ErrSubsiteInsufficientBalance)
	for i := 0; i < 2; i++ {
		out, err := billing.Apply(ctx, usage("a", 5, 3))
		require.NoError(t, err)
		require.Equal(t, i == 0, out.Applied)
	}
	// 3 USD at 10 CNY and 2 at 7 CNY. Supply is 1.8*8 + 1.2*7.
	check(8, 0, 44, 22.8, 21.2)
	_, err = db.Exec(`UPDATE users SET deleted_at=now() WHERE id=3`)
	require.NoError(t, err)
	_, err = billing.Apply(ctx, usage("b", 5, 3))
	require.ErrorIs(t, err, service.ErrUserNotFound)
	_, err = db.Exec(`UPDATE users SET deleted_at=NULL WHERE id=3`)
	require.NoError(t, err)
	check(8, 0, 44, 22.8, 21.2)
	_, err = db.Exec(`UPDATE subsites SET supply_balance=20 WHERE id=1`)
	require.NoError(t, err)
	_, err = billing.ApplyBatch(ctx, []*service.UsageBillingCommand{usage("a", 5, 3), usage("b", 5, 3), usage("c", 5, 3)})
	require.NoError(t, err)
	// The last 2 USD come from the existing balance and consume only 1.2 of supply.
	check(0, 18.8, 100, 56.4, 43.6)
	view, err := sales.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	retail, err := view.RetailCost.Float64()
	require.NoError(t, err)
	require.Equal(t, 2.0, retail)
	ownCost, err := view.SupplyCost.Float64()
	require.NoError(t, err)
	require.Equal(t, 1.2, ownCost)
	// Repaying existing debt must not create a second spendable balance.
	_, err = db.Exec(`UPDATE users SET balance=-1 WHERE id=3;UPDATE subsites SET payment_mode='platform' WHERE id=1`)
	require.NoError(t, err)
	pay(service.SubsiteRecharge{PriceCNY: "6.11", CreditUSD: "3"}, "debt", "0.9", 611)
	check(2, 18.8, 100, 56.4, 43.6)
	_, err = billing.ApplyBatch(ctx, []*service.UsageBillingCommand{usage("tiny", 0.00000001, 0.00000001), usage("rest", 1.99999999, 1.99999999)})
	require.NoError(t, err)
	check(0, 18.8, 100+6.11*2/3, 58.2, 43.6+6.11*2/3-1.8)
}
