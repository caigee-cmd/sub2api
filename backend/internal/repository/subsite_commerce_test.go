//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func commerceFixture(t *testing.T) (*sql.DB, *service.SubsiteService) {
	t.Helper()
	db := subsiteCustomerDB(t)
	_, err := db.Exec(`INSERT INTO users(id) VALUES (5),(6);
      UPDATE users SET balance=100.13 WHERE id=1;
      UPDATE subsites SET payment_mode='independent',published=true,payment_instructions='Test transfer';
      INSERT INTO subsite_customers(id,site_id,user_id,label,email,password_hash) VALUES
      (11,1,3,'Private label','a@example.test','test'),(12,1,4,'Legacy',NULL,NULL),
      (13,1,5,'Second customer','b@example.test','test'),(21,2,6,'Other site','a@example.test','test');`)
	require.NoError(t, err)
	return db, service.NewSubsiteService(NewSubsiteRepository(db))
}

func testRecharge() service.SubsiteRecharge {
	return service.SubsiteRecharge{PriceCNY: "30.15", CreditUSD: "5.13"}
}

func TestSubsiteCommerceOrders(t *testing.T) {
	db, s := commerceFixture(t)
	_, err := db.Exec(`UPDATE subsites SET supply_balance=20`)
	require.NoError(t, err)
	r := NewSubsiteRepository(db).(service.SubsiteCommerceRepository)
	ctx := context.Background()
	_, err = r.SubmitOrder(ctx, 2, 11, testRecharge(), "ref-1")
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	first, err := r.SubmitOrder(ctx, 1, 11, testRecharge(), "Ref-1")
	require.NoError(t, err)
	retry, err := r.SubmitOrder(ctx, 1, 11, service.SubsiteRecharge{PriceCNY: "30.15", CreditUSD: "5"}, "ref-1")
	require.NoError(t, err)
	require.Equal(t, first.ID, retry.ID)
	require.Equal(t, "5.13", retry.CreditUSD.String(), "retry keeps the original quote")
	_, err = r.SubmitOrder(ctx, 1, 11, service.SubsiteRecharge{PriceCNY: "30.16", CreditUSD: "5.13"}, "ref-1")
	require.ErrorIs(t, err, service.ErrSubsiteReferenceUsed)
	_, err = r.SubmitOrder(ctx, 1, 13, testRecharge(), "ref-1")
	require.ErrorIs(t, err, service.ErrSubsiteReferenceUsed)
	_, err = s.ReviewOrder(ctx, 2, first.ID, "approved", "")
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	_, err = s.ReviewOrder(ctx, 1, first.ID, "rejected", "  ")
	require.ErrorIs(t, err, service.ErrSubsiteInvalid)
	_, err = s.ReviewOrder(ctx, 1, first.ID, "rejected", "Not received")
	require.NoError(t, err)
	second, err := r.SubmitOrder(ctx, 1, 11, testRecharge(), "ref-1")
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	_, err = db.Exec(`UPDATE subsites SET payment_instructions='' WHERE id=1`)
	require.NoError(t, err)
	_, err = r.SubmitOrder(ctx, 1, 11, testRecharge(), "ref-2")
	require.ErrorIs(t, err, service.ErrSubsiteRechargeUnavailable)
	for i := 0; i < 2; i++ {
		userID, err := s.ReviewOrder(ctx, 1, second.ID, "approved", "")
		require.NoError(t, err)
		require.Equal(t, int64(3), userID)
	}
	_, err = s.ReviewOrder(ctx, 1, second.ID, "rejected", "Again")
	require.ErrorIs(t, err, service.ErrSubsiteOrderConflict)
	var balance string
	require.NoError(t, db.QueryRow(`SELECT balance FROM users WHERE id=3`).Scan(&balance))
	require.Equal(t, "5.13000000", balance, "credits apply only after approval and exactly once")
	wallet, err := s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.Len(t, wallet.Orders, 2)
	require.Equal(t, "Not received", wallet.Orders[1].Reason)
	require.Len(t, wallet.Entries, 1)
	require.Equal(t, "order", wallet.Entries[0].Kind)
	raw, err := json.Marshal(wallet)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "Private label")
	require.NotContains(t, string(raw), "plan")
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "Private label", view.Orders[0].Label)
	require.Equal(t, "30.15", view.Orders[0].PriceCNY.String())
	var direct bool
	require.NoError(t, db.QueryRow(`SELECT bool_and(plan_id IS NULL AND plan_name='余额充值') FROM subsite_orders`).Scan(&direct))
	require.True(t, direct)
}

func TestSubsiteCommerceWallet(t *testing.T) {
	db, s := commerceFixture(t)
	ctx := context.Background()
	for _, v := range []json.Number{"", "0.00", "-0", "-1", "0.001", "1000000.01", "1000001", "1e3"} {
		_, err := s.FundSupply(ctx, 1, service.SubsiteTransfer{Amount: v, RequestID: "request-1"})
		require.ErrorIs(t, err, service.ErrSubsiteInvalid)
	}
	tr := service.SubsiteTransfer{Amount: "100.14", RequestID: "request-1"}
	_, err := s.FundSupply(ctx, 1, tr)
	require.ErrorIs(t, err, service.ErrSubsiteInsufficientBalance)
	tr.Amount = "10.11"
	for i := 0; i < 2; i++ {
		_, err = s.FundSupply(ctx, 1, tr)
		require.NoError(t, err)
	}
	tr.Amount = "10.12"
	_, err = s.FundSupply(ctx, 1, tr)
	require.ErrorIs(t, err, service.ErrSubsiteRequestConflict)
	_, err = s.AdjustBalance(ctx, 1, 11, tr)
	require.ErrorIs(t, err, service.ErrSubsiteInvalid)
	tr.Note = "Test credit"
	for _, id := range []int64{12, 21} {
		_, err = s.AdjustBalance(ctx, 1, id, tr)
		require.ErrorIs(t, err, service.ErrSubsiteCustomer, "legacy and other sites' users are not merchant wallets")
	}
	for i := 0; i < 2; i++ {
		_, err = s.AdjustBalance(ctx, 1, 11, tr)
		require.NoError(t, err)
	}
	_, err = s.AdjustBalance(ctx, 1, 13, tr)
	require.ErrorIs(t, err, service.ErrSubsiteRequestConflict)
	tr = service.SubsiteTransfer{Amount: "-10.13", RequestID: "request-2", Note: "Correction"}
	_, err = s.AdjustBalance(ctx, 1, 11, tr)
	require.ErrorIs(t, err, service.ErrSubsiteInsufficientBalance)
	tr.Amount = "-0.01"
	_, err = s.AdjustBalance(ctx, 1, 11, tr)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO subsite_sales(site_id,customer_id,api_key_id,request_id,group_id,base_cost,retail_cost,supply_cost)
        VALUES(1,11,1,'test',1,10,15,8),(2,21,2,'other',1,88,88,11)`)
	require.NoError(t, err)
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "90.02000000", view.MainBalance.String())
	require.Equal(t, "10.1100000000", view.SupplyBalance.String())
	require.Equal(t, "7.0000000000", view.GrossProfit.String())
	require.Len(t, view.Entries, 4)
	require.Equal(t, "-8.0000000000", view.Entries[0].Amount.String())
	wallet, err := s.Wallet(ctx, 1, 11, 1)
	require.NoError(t, err)
	require.Len(t, wallet.Entries, 3)
	require.Equal(t, "-15.0000000000", wallet.Entries[0].Amount.String())
	wallet, err = s.Wallet(ctx, 1, 13, 1)
	require.NoError(t, err)
	require.Empty(t, wallet.Entries)
	_, err = s.Wallet(ctx, 1, 21, 1)
	require.ErrorIs(t, err, service.ErrSubsiteAccess)
	_, err = s.Wallet(ctx, 1, 0, 1)
	require.ErrorIs(t, err, service.ErrSubsiteInvalid)
}

func TestSubsiteCommerceRedeem(t *testing.T) {
	db, s := commerceFixture(t)
	_, err := db.Exec(`UPDATE subsites SET supply_balance=20`)
	require.NoError(t, err)
	ctx := context.Background()
	code, err := s.IssueCode(ctx, 1, "7.01")
	require.NoError(t, err)
	_, err = s.RedeemCode(ctx, 2, 21, code)
	require.ErrorIs(t, err, service.ErrSubsiteCodeInvalid)
	require.NoError(t, s.SetCustomerStatus(ctx, 1, 11, "paused"))
	_, err = s.RedeemCode(ctx, 1, 11, code)
	require.ErrorIs(t, err, service.ErrSubsiteCustomer)
	require.NoError(t, s.SetCustomerStatus(ctx, 1, 11, "active"))
	// Force a failure after the code was claimed; a second attempt must work.
	_, err = db.Exec(`ALTER TABLE users ADD CONSTRAINT fail_credit CHECK (id<>3 OR balance=0)`)
	require.NoError(t, err)
	_, err = s.RedeemCode(ctx, 1, 11, code)
	require.Error(t, err)
	_, err = db.Exec(`ALTER TABLE users DROP CONSTRAINT fail_credit`)
	require.NoError(t, err)
	amount, err := s.RedeemCode(ctx, 1, 11, code)
	require.NoError(t, err)
	require.Equal(t, "7.01", amount.String())
	_, err = s.RedeemCode(ctx, 1, 13, code)
	require.ErrorIs(t, err, service.ErrSubsiteCodeInvalid)
	view, err := s.Commerce(ctx, 1, 1)
	require.NoError(t, err)
	require.Len(t, view.Codes, 1)
	require.Equal(t, "redeemed", view.Codes[0].Status)
	require.Equal(t, int64(11), view.Codes[0].CustomerID)
	require.Len(t, view.Entries, 1)
	raw, err := json.Marshal(view)
	require.NoError(t, err)
	require.NotContains(t, string(raw), code)
}
