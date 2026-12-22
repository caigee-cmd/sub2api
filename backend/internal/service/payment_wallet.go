package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const walletPaymentType = "wallet"

type WalletQuote struct {
	Amount       float64 `json:"amount"`
	WalletAmount float64 `json:"wallet_amount"`
	Balance      float64 `json:"balance"`
	plan         *dbent.SubscriptionPlan
	credit       float64
}

func (s *PaymentService) WalletQuote(ctx context.Context, req CreateOrderRequest) (*WalletQuote, error) {
	cfg, err := s.configService.GetPaymentConfig(ctx)
	if err != nil {
		return nil, err
	}
	u, err := s.entClient.User.Get(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	return s.quoteWallet(ctx, req, cfg, u)
}

func (s *PaymentService) quoteWallet(ctx context.Context, req CreateOrderRequest, cfg *PaymentConfig, u *dbent.User) (*WalletQuote, error) {
	if !cfg.Enabled || !cfg.WalletSubscriptionEnabled {
		return nil, infraerrors.Forbidden("WALLET_DISABLED", "wallet payment is disabled")
	}
	if u.Status != payment.EntityStatusActive {
		return nil, infraerrors.Forbidden("USER_INACTIVE", "user account is disabled")
	}
	plan, err := s.validateSubOrder(ctx, req)
	if err != nil {
		return nil, err
	}
	q := &WalletQuote{plan: plan, Balance: u.Balance, Amount: plan.Price}
	if req.UpgradeFromSubscriptionID != nil {
		preview, err := s.validateUpgradeOrder(ctx, req)
		if err != nil {
			return nil, err
		}
		q.plan, q.Amount, q.credit = preview.NewPlan, preview.Payable, preview.Credit
	}
	// Same CNY price as external checkout, then the base recharge rate. Neither a fee nor another bonus.
	cny := calculateSubscriptionGatewayBaseAmount(q.Amount, cfg.SubscriptionUSDToCNYRate, "CNY")
	q.WalletAmount = calculateCreditedBalance(cny, cfg.BalanceRechargeMultiplier)
	if q.WalletAmount <= 0 {
		return nil, infraerrors.BadRequest("INVALID_AMOUNT", "invalid wallet price")
	}
	return q, nil
}

func walletResponse(o *dbent.PaymentOrder) *CreateOrderResponse {
	return &CreateOrderResponse{
		OrderID: o.ID, Amount: o.Amount, PayAmount: o.PayAmount, PaymentType: o.PaymentType,
		Status: o.Status, Currency: PaymentOrderCurrency(o), OutTradeNo: o.OutTradeNo, ExpiresAt: o.ExpiresAt,
	}
}

func (s *PaymentService) createWalletOrder(ctx context.Context, req CreateOrderRequest, cfg *PaymentConfig) (*CreateOrderResponse, error) {
	if req.OrderType != payment.OrderTypeSubscription || req.PlanID <= 0 || req.WalletAmount <= 0 || req.Amount <= 0 || s.subscriptionSvc == nil {
		return nil, infraerrors.BadRequest("INVALID_WALLET_ORDER", "wallet payment requires a subscription quote")
	}
	if len(req.WalletRequestID) != 32 {
		return nil, infraerrors.BadRequest("INVALID_WALLET_REQUEST_ID", "invalid wallet request ID")
	}
	key, err := hex.DecodeString(req.WalletRequestID)
	if err != nil {
		return nil, infraerrors.BadRequest("INVALID_WALLET_REQUEST_ID", "invalid wallet request ID")
	}
	// out_trade_no has a unique index; scope the durable idempotency key to the authenticated user.
	ref := fmt.Sprintf("W%d_%x", req.UserID, key)
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	parent := ctx
	ctx = dbent.NewTxContext(ctx, tx)
	query := tx.User.Query().Where(user.ID(req.UserID))
	if tx.Client().Driver().Dialect() == dialect.Postgres {
		query.ForUpdate()
	}
	u, err := query.Only(ctx)
	if err != nil {
		return nil, err
	}
	existing, err := tx.PaymentOrder.Query().Where(paymentorder.OutTradeNo(ref)).Only(ctx)
	if err == nil {
		if existing.UserID != u.ID || existing.PaymentType != walletPaymentType ||
			existing.PlanID == nil || *existing.PlanID != req.PlanID ||
			existing.Amount != req.Amount || existing.PayAmount != req.WalletAmount ||
			!sameWalletSource(existing.UpgradeFromSubscriptionID, req.UpgradeFromSubscriptionID) ||
			existing.Status != OrderStatusCompleted {
			return nil, infraerrors.Conflict("WALLET_REQUEST_CONFLICT", "request already used for a different or refunded order")
		}
		return walletResponse(existing), nil
	}
	if !dbent.IsNotFound(err) {
		return nil, err
	}
	if id := req.UpgradeFromSubscriptionID; id != nil {
		old, err := s.subscriptionSvc.userSubRepo.GetByIDForUpdate(ctx, *id)
		if err != nil || old.UserID != u.ID {
			return nil, ErrSubscriptionNotFound
		}
	}
	q, err := s.quoteWallet(ctx, req, cfg, u)
	if err != nil {
		return nil, err
	}
	if req.Amount != q.Amount || req.WalletAmount != q.WalletAmount {
		return nil, infraerrors.Conflict("WALLET_QUOTE_CHANGED", "price changed, please confirm again")
	}
	change, err := s.userRepo.AdjustBalance(ctx, u.ID, -q.WalletAmount)
	if errors.Is(err, ErrBalanceNegative) {
		return nil, infraerrors.Conflict("WALLET_INSUFFICIENT", "insufficient wallet balance")
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	days := psComputeValidityDays(q.plan.ValidityDays, q.plan.ValidityUnit)
	if days <= 0 || days > MaxValidityDays {
		return nil, infraerrors.BadRequest("INVALID_PLAN", "invalid plan duration")
	}
	o, err := tx.PaymentOrder.Create().SetUserID(u.ID).SetUserEmail(u.Email).SetUserName(u.Username).
		SetAmount(q.Amount).SetPayAmount(q.WalletAmount).SetFeeRate(0).SetPaymentType(walletPaymentType).
		SetOutTradeNo(ref).SetRechargeCode(ref).SetPaymentTradeNo("").SetOrderType(payment.OrderTypeSubscription).
		SetPlanID(req.PlanID).SetSubscriptionGroupID(q.plan.GroupID).SetSubscriptionDays(days).
		SetNillableUpgradeFromSubscriptionID(req.UpgradeFromSubscriptionID).SetProrationCredit(q.credit).
		SetStatus(OrderStatusCompleted).SetPaidAt(now).SetCompletedAt(now).SetExpiresAt(now).
		SetClientIP(req.ClientIP).SetSrcHost(req.SrcHost).Save(ctx)
	if err != nil {
		return nil, err
	}
	var oldGroupID int64
	var sub *UserSubscription
	note := paymentSubscriptionOrderNote(o.ID)
	if req.UpgradeFromSubscriptionID != nil {
		sub, oldGroupID, err = s.subscriptionSvc.FulfillUpgradeSubscription(ctx, u.ID, *req.UpgradeFromSubscriptionID, q.plan, note)
	} else {
		sub, _, err = s.subscriptionSvc.assignOrExtendSubscription(ctx, &AssignSubscriptionInput{
			UserID: u.ID, GroupID: q.plan.GroupID, ValidityDays: days, Notes: note, PlanID: o.PlanID,
		}, true)
	}
	if err != nil {
		return nil, err
	}
	if err = walletAudit(ctx, tx, o, "SUBSCRIPTION_SUCCESS", "system", sub.ID, change); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateWalletCaches(context.WithoutCancel(parent), o, oldGroupID)
	s.dispatchPaymentFulfillmentNotification(o, "SUBSCRIPTION_SUCCESS")
	return walletResponse(o), nil
}

func sameWalletSource(a, b *int64) bool { return a == b || (a != nil && b != nil && *a == *b) }

func walletAudit(ctx context.Context, tx *dbent.Tx, o *dbent.PaymentOrder, action, operator string, subID int64, change BalanceChange) error {
	detail, err := json.Marshal(map[string]any{"subscriptionID": subID, "walletAmount": o.PayAmount, "balanceBefore": change.Old, "balanceAfter": change.New, "refundReason": o.RefundReason})
	if err != nil {
		return err
	}
	return tx.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(o.ID, 10)).SetAction(action).SetOperator(operator).SetDetail(string(detail)).Exec(ctx)
}

func (s *PaymentService) invalidateWalletCaches(ctx context.Context, o *dbent.PaymentOrder, oldGroupID int64) {
	s.invalidateRefundBalanceCache(ctx, o.UserID)
	for _, gid := range []int64{*o.SubscriptionGroupID, oldGroupID} {
		if gid > 0 {
			if err := s.subscriptionSvc.invalidateSubscriptionCaches(o.UserID, gid); err != nil {
				slog.Warn("wallet subscription cache invalidation", "orderID", o.ID, "err", err)
			}
		}
	}
}

// Refund exactly the original debit, even if the rates have changed. As with
// provider refunds, an upgrade refund removes the new term; it does not restore the old plan.
func (s *PaymentService) refundWalletOrder(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	txCtx := dbent.NewTxContext(ctx, tx)
	o := p.Order
	n, err := tx.PaymentOrder.Update().Where(paymentorder.ID(o.ID), paymentorder.PaymentTypeEQ(walletPaymentType), paymentorder.StatusEQ(OrderStatusCompleted)).
		SetStatus(OrderStatusRefunded).SetRefundAmount(o.Amount).SetRefundReason(p.Reason).SetRefundAt(time.Now()).SetForceRefund(p.Force).Save(txCtx)
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, infraerrors.Conflict("CONFLICT", "order status changed")
	}
	// A credit must work even for accounts with usage arrears.
	u, err := tx.User.UpdateOneID(o.UserID).AddBalance(o.PayAmount).Save(txCtx)
	if err != nil {
		return nil, err
	}
	days := 0
	if p.SubscriptionID > 0 {
		sub, err := s.subscriptionSvc.userSubRepo.GetByIDForUpdate(txCtx, p.SubscriptionID)
		if err != nil {
			return nil, err
		}
		if sub.UserID != o.UserID || sub.GroupID != *o.SubscriptionGroupID || !hasPaymentSubscriptionOrderNote(sub.Notes, paymentSubscriptionOrderNote(o.ID)) {
			return nil, infraerrors.Conflict("SUBSCRIPTION_CHANGED", "subscription does not match this order")
		}
		days = *o.SubscriptionDays
		expiry := sub.ExpiresAt.AddDate(0, 0, -days)
		if expiry.After(time.Now()) {
			err = s.subscriptionSvc.userSubRepo.ExtendExpiry(txCtx, sub.ID, expiry)
		} else {
			err = s.subscriptionSvc.userSubRepo.Delete(txCtx, sub.ID)
		}
		if err != nil {
			return nil, err
		}
	} else if !p.Force {
		return nil, ErrSubscriptionNotFound
	}
	refunded := *o
	refunded.RefundReason = &p.Reason
	if err = walletAudit(txCtx, tx, &refunded, "REFUND_SUCCESS", "admin", p.SubscriptionID, BalanceChange{Old: u.Balance - o.PayAmount, New: u.Balance}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateWalletCaches(context.WithoutCancel(ctx), o, 0)
	return &RefundResult{Success: true, SubDaysDeducted: days}, nil
}
