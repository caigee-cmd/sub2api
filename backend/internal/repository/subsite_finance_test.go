//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestSubsiteConcurrentPayouts(t *testing.T) {
	// Two real PostgreSQL sessions must see the same schema. pg_temp is
	// connection-local, so this case uses a private disposable schema.
	db := subsiteTestConnection(t)
	schema := fmt.Sprintf("subsite_finance_test_%d", time.Now().UnixNano())
	_, err := db.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		require.NoError(t, err)
	})
	_, err = db.Exec(`SET search_path TO ` + schema)
	require.NoError(t, err)
	createSubsiteTestTables(t, db)
	migrateSubsitePaymentModes(t, db)
	_, err = db.Exec(`UPDATE subsites SET published=true WHERE id=1;
		INSERT INTO subsite_customers(id,site_id,user_id,label,email,password_hash)
		    VALUES(11,1,3,'Buyer','buyer@example.test','test')`)
	require.NoError(t, err)
	repo := NewSubsiteRepository(db)
	r := repo.(service.SubsitePaymentRepository)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	o, err := r.CreatePaymentOrder(ctx, 1, 11, service.SubsiteRecharge{PriceCNY: "20", CreditUSD: "2"},
		"alipay", "request-1", "deposit", time.Now().Add(time.Hour), checkoutPlatformChannel(1))
	require.NoError(t, err)
	_, err = r.SettlePaymentOrder(ctx, o.Channel.ID, o.Reference, "receipt", 2000)
	require.NoError(t, err)
	_, err = db.Exec(`WITH sale AS (
	    INSERT INTO subsite_sales(site_id,customer_id,api_key_id,request_id,group_id,base_cost,retail_cost,supply_cost,platform_retail_usd,platform_supply_usd)
	    VALUES(1,11,1,'usage',1,1,2,1.001,2,1.001) RETURNING id
	) INSERT INTO subsite_platform_commissions(sale_id,order_id,retail_usd,supply_usd,sales_cny,supply_cny)
	    SELECT id,$1,2,1.001,20,5.005 FROM sale`, o.ID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE subsite_platform_lots SET remaining_usd=0; UPDATE users SET balance=0 WHERE id=3`)
	require.NoError(t, err)
	second := subsiteTestConnection(t)
	_, err = second.Exec(`SET search_path TO ` + schema)
	require.NoError(t, err)
	s := service.NewSubsiteService(repo)
	other := service.NewSubsiteService(NewSubsiteRepository(second))
	ready := make(chan struct{})
	results := make(chan error, 2)
	for i, client := range []*service.SubsiteService{s, other} {
		go func() {
			<-ready
			results <- client.RequestPayout(ctx, 1, service.SubsitePayoutRequest{
				RequestID: fmt.Sprintf("payout-%d", i), AmountCNY: "14.99", Note: "Alice",
			})
		}()
	}
	close(ready)
	a, b := <-results, <-results
	require.True(t, (a == nil && errors.Is(b, service.ErrSubsiteInsufficientBalance)) ||
		(b == nil && errors.Is(a, service.ErrSubsiteInsufficientBalance)), "got %v / %v", a, b)
	out, err := s.OwnerSettlements(ctx, 1, 1)
	require.NoError(t, err)
	require.Len(t, out.Items, 1)
	require.Equal(t, "0.00", out.AvailableCNY.String())
	require.Equal(t, "14.99", out.FrozenCNY.String())
	require.NoError(t, s.ReviewPayout(ctx, 4, 1, out.Items[0].ID, service.SubsitePayoutReview{Decision: "rejected", Reason: "Check account"}))
	out, err = s.OwnerSettlements(ctx, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "14.99", out.AvailableCNY.String())
}

func TestSubsitePayoutAndReversal(t *testing.T) {
	db, s, payments := subsitePaymentFixture(t)
	ctx := context.Background()
	for _, name := range []string{"071_add_usage_billing_dedup.sql", "073_add_usage_billing_dedup_archive.sql"} {
		m, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.Exec(string(m))
		require.NoError(t, err)
	}
	require.NoError(t, payments.SetPaymentMode(ctx, 1, "platform"))
	key, _, err := NewSubsiteRepository(db).CreateCustomerKey(ctx, 3, 11, 1, "sk-shop")
	require.NoError(t, err)
	billing := NewUsageBillingRepository(nil, db)
	use := func(ref string, amount float64) {
		t.Helper()
		_, err := billing.Apply(ctx, &service.UsageBillingCommand{
			RequestID: ref, APIKeyID: key, UserID: 3, BalanceCost: amount,
			SubsiteSale: &service.SubsiteSale{SiteID: 1, CustomerID: 11, GroupID: 1, BaseCost: amount, SupplyCost: amount / 2},
		})
		require.NoError(t, err)
	}
	pay := func(ref string) *service.SubsitePaymentOrder {
		t.Helper()
		o, err := payments.CreatePaymentOrder(ctx, 1, 11, service.SubsiteRecharge{PriceCNY: "100", CreditUSD: "10"},
			"alipay", "request-"+ref, ref, time.Now().Add(time.Hour), checkoutPlatformChannel(1))
		require.NoError(t, err)
		_, err = payments.SettlePaymentOrder(ctx, o.Channel.ID, ref, "trade-"+ref, 10000)
		require.NoError(t, err)
		return o
	}
	report := func(available, frozen, paid, debt float64) *service.SubsiteSettlementReport {
		t.Helper()
		view, err := s.OwnerSettlements(ctx, 1, 1)
		require.NoError(t, err)
		admin, err := s.AdminSettlements(ctx, 1, 1)
		require.NoError(t, err)
		require.Equal(t, admin, view)
		for i, field := range []json.Number{view.AvailableCNY, view.FrozenCNY, view.PaidCNY, view.DebtCNY} {
			v, err := field.Float64()
			require.NoError(t, err)
			require.Equal(t, []float64{available, frozen, paid, debt}[i], v)
		}
		return view
	}
	first := pay("first")
	report(0, 0, 0, 0)
	use("one", 4) // Recognized 40 CNY minus 2 USD supply at 5 CNY.
	report(30, 0, 0, 0)
	request := service.SubsitePayoutRequest{RequestID: "payout-1", AmountCNY: "12.55", Note: "Alice"}
	for range 2 {
		require.NoError(t, s.RequestPayout(ctx, 1, request))
	}
	request.AmountCNY = "12.56"
	require.ErrorIs(t, s.RequestPayout(ctx, 1, request), service.ErrSubsiteRequestConflict)
	view := report(17.45, 12.55, 0, 0)
	require.Len(t, view.Items, 1)
	id := view.Items[0].ID
	approve := service.SubsitePayoutReview{Decision: "approved"}
	paid := service.SubsitePayoutReview{Decision: "paid", Proof: "Bank-Transfer-01"}
	require.ErrorIs(t, s.ReviewPayout(ctx, 4, 2, id, approve), service.ErrSubsitePayoutConflict)
	require.ErrorIs(t, s.ReviewPayout(ctx, 4, 1, id, paid), service.ErrSubsitePayoutConflict)
	require.NoError(t, s.ReviewPayout(ctx, 4, 1, id, approve))
	for range 2 {
		require.NoError(t, s.ReviewPayout(ctx, 4, 1, id, paid))
	}
	require.ErrorIs(t, s.ReviewPayout(ctx, 4, 1, id, approve), service.ErrSubsitePayoutConflict)
	request.RequestID, request.AmountCNY = "payout-2", "17.46"
	require.ErrorIs(t, s.RequestPayout(ctx, 1, request), service.ErrSubsiteInsufficientBalance)
	request.AmountCNY = "17.45"
	require.NoError(t, s.RequestPayout(ctx, 1, request))
	id = report(0, 17.45, 12.55, 0).Items[0].ID
	sites, _, err := s.List(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, sites[1].OpenPayouts)
	require.NoError(t, s.ReviewPayout(ctx, 4, 1, id, approve))
	paid.Proof = "bank-transfer-01"
	require.ErrorIs(t, s.ReviewPayout(ctx, 4, 1, id, paid), service.ErrSubsiteProofUsed)
	other, err := s.OwnerSettlements(ctx, 2, 1)
	require.NoError(t, err)
	require.Empty(t, other.Items)
	// A refund after approval must release the hold and retain the real payout.
	rev := service.SubsiteReversal{Kind: "refund", Proof: "refund-proof", Reason: "private memo"}
	_, err = s.ReverseOrder(ctx, 4, 2, first.ID, rev)
	require.ErrorIs(t, err, service.ErrSubsiteReversalConflict)
	for range 2 {
		uid, err := s.ReverseOrder(ctx, 4, 1, first.ID, rev)
		require.NoError(t, err)
		require.EqualValues(t, 3, uid)
	}
	_, err = payments.SettlePaymentOrder(ctx, first.Channel.ID, first.Reference, "trade-first", 10000)
	require.NoError(t, err)
	view = report(0, 0, 12.55, 12.55)
	require.Equal(t, "rejected", view.Items[0].Status)
	require.Equal(t, "paid", view.Items[1].Status)
	require.ErrorIs(t, s.ReviewPayout(ctx, 4, 1, id, paid), service.ErrSubsitePayoutConflict)
	var balance string
	require.NoError(t, db.QueryRow(`SELECT balance FROM users WHERE id=3`).Scan(&balance))
	require.Equal(t, "-4.00000000", balance)
	wallet, err := s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.Len(t, wallet.Entries, 3)
	require.Equal(t, "refund", wallet.Entries[0].Kind)
	require.Equal(t, "refund", wallet.Orders[0].Reversal)
	raw, err := json.Marshal(wallet)
	require.NoError(t, err)
	require.NotContains(t, string(raw), rev.Proof)
	require.NotContains(t, string(raw), rev.Reason)
	found, err := s.AdminOrders(ctx, 1, 1, "reversed", "TRADE-FIRST")
	require.NoError(t, err)
	require.Len(t, found.Items, 1)
	require.Equal(t, rev.Proof, found.Items[0].ReversalProof)
	commission, err := found.Items[0].ReversedCommissionCNY.Float64()
	require.NoError(t, err)
	require.Equal(t, 30.0, commission)
	second := pay("second")
	_, err = s.ReverseOrder(ctx, 4, 1, second.ID, rev)
	require.ErrorIs(t, err, service.ErrSubsiteProofUsed)
	use("two", 2)
	report(2.45, 0, 12.55, 0)
	commerce, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	n, err := commerce.PendingCommissionCNY.Float64()
	require.NoError(t, err)
	require.Equal(t, 2.45, n)
	require.Equal(t, "4.00000000", commerce.PlatformCreditUSD.String())
}

func TestSubsiteOrderReconciliation(t *testing.T) {
	db, s, r := subsitePaymentFixture(t)
	ctx := context.Background()
	auto, err := r.CreatePaymentOrder(ctx, 1, 11, testRecharge(), "alipay", "request-01", "checkout-ss",
		time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	manual, err := s.SubmitOrder(ctx, 1, 11, "8.15", "1", "manual")
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE subsite_orders SET created_at=now()-interval '2 minutes';
		UPDATE subsites SET paused=true, supply_balance=0 WHERE id=1`)
	require.NoError(t, err)
	found, err := s.AdminOrders(ctx, 1, 1, "abnormal", "checkout")
	require.NoError(t, err)
	require.Len(t, found.Items, 1)
	require.Equal(t, auto.ID, found.Items[0].ID)
	require.True(t, found.Items[0].Abnormal)
	sites, _, err := s.List(ctx)
	require.NoError(t, err)
	require.True(t, sites[1].Paused)
	require.EqualValues(t, 1, sites[1].AbnormalOrders)
	require.Zero(t, sites[0].AbnormalOrders)
	pending, err := s.AdminOrders(ctx, 1, 1, "pending", "")
	require.NoError(t, err)
	require.EqualValues(t, 2, pending.Total)
	_, _, err = s.SyncAdminPayment(ctx, 1, manual.ID)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, _, err = s.SyncAdminPayment(ctx, 2, auto.ID)
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	rev := service.SubsiteReversal{Kind: "chargeback", Proof: "chargeback-123", Reason: "Dispute lost"}
	_, err = s.ReverseOrder(ctx, 4, 1, auto.ID, rev)
	require.ErrorIs(t, err, service.ErrSubsiteReversalConflict)
	_, err = r.SettlePaymentOrder(ctx, auto.Channel.ID, auto.Reference, "paid", 3015)
	require.NoError(t, err)
	_, err = s.ReviewOrder(ctx, 1, manual.ID, "approved", "")
	require.NoError(t, err)
	// A wallet failure must also roll back the reversal and free its proof.
	_, err = db.Exec(`ALTER TABLE users ADD CONSTRAINT test_no_debit CHECK(id<>3 OR balance>=10)`)
	require.NoError(t, err)
	_, err = s.ReverseOrder(ctx, 4, 1, auto.ID, rev)
	require.Error(t, err)
	found, err = s.AdminOrders(ctx, 1, 1, "reversed", "")
	require.NoError(t, err)
	require.Zero(t, found.Total)
	_, err = db.Exec(`ALTER TABLE users DROP CONSTRAINT test_no_debit`)
	require.NoError(t, err)
	_, err = s.ReverseOrder(ctx, 4, 1, auto.ID, rev)
	require.NoError(t, err)
	rev.Kind, rev.Proof = "refund", "other"
	_, err = s.ReverseOrder(ctx, 4, 1, auto.ID, rev)
	require.ErrorIs(t, err, service.ErrSubsiteReversalConflict)
	checked, _, err := s.SyncAdminPayment(ctx, 1, auto.ID)
	require.NoError(t, err)
	require.Equal(t, "chargeback", checked.Reversal)
	_, err = s.ReverseOrder(ctx, 4, 1, manual.ID, rev)
	require.NoError(t, err)
	_, err = s.ReviewOrder(ctx, 1, manual.ID, "approved", "")
	require.NoError(t, err)
	var correct bool
	require.NoError(t, db.QueryRow(`SELECT balance=0 AND (SELECT count(*) FROM subsite_wallet_entries)=4
	    AND (SELECT supply_balance=0 FROM subsites WHERE id=1) FROM users WHERE id=3`).Scan(&correct))
	require.True(t, correct)
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "refund", view.Orders[0].Reversal)
	require.Equal(t, "chargeback", view.Orders[1].Reversal)
	other, err := s.AdminOrders(ctx, 2, 1, "all", "")
	require.NoError(t, err)
	require.Zero(t, other.Total)
}
