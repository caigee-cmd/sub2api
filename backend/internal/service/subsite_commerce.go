package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrSubsiteRechargeUnavailable = infraerrors.Conflict("SUBSITE_RECHARGE_UNAVAILABLE", "Recharge amount or payment method unavailable")
	ErrSubsiteRechargeRateChanged = infraerrors.Conflict("SUBSITE_RECHARGE_RATE_CHANGED", "Recharge rate changed; check the new balance and try again")
	ErrSubsiteOrderLimit          = infraerrors.Conflict("SUBSITE_ORDER_LIMIT", "Pending orders or payment amount exceed the limit")
	ErrSubsiteReferenceUsed       = infraerrors.Conflict("SUBSITE_REFERENCE_USED", "Payment reference already in use")
	ErrSubsiteOrderConflict       = infraerrors.Conflict("SUBSITE_ORDER_CONFLICT", "Order not available for this decision")
	ErrSubsiteCodeInvalid         = infraerrors.BadRequest("SUBSITE_CODE_INVALID", "Invalid or already used redemption code")
	ErrSubsiteRequestConflict     = infraerrors.Conflict("SUBSITE_REQUEST_CONFLICT", "Request ID was already used with different parameters")
	ErrSubsiteInsufficientBalance = infraerrors.Conflict("SUBSITE_INSUFFICIENT_BALANCE", "Insufficient available balance")

	subsiteMoney     = regexp.MustCompile(`^-?(?:(?:0|[1-9][0-9]{0,5})(?:\.[0-9]{1,2})?|1000000(?:\.0{1,2})?)$`)
	subsiteRequestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,96}$`)
	subsiteCode      = regexp.MustCompile(`^SC-[0-9A-F]{32}$`)
)

// Validate the customer-entered decimal before doing any currency conversion.
func validSubsiteMoney(n json.Number, signed bool) bool {
	v := n.String()
	return subsiteMoney.MatchString(v) && (signed || v[0] != '-') && strings.Trim(v, "-0.") != ""
}

type SubsiteOrder struct {
	PaymentMode  string      `json:"payment_mode"`
	PlatformRate json.Number `json:"-"`
	ID           int64       `json:"id"`
	CustomerID   int64       `json:"customer_id,omitempty"`
	Label        string      `json:"label,omitempty"`
	PriceCNY     json.Number `json:"price_cny"`
	CreditUSD    json.Number `json:"credit_usd"`
	Reference    string      `json:"reference"`
	Status       string      `json:"status"`
	Reversal     string      `json:"reversal,omitempty"`
	CreatedAt    time.Time   `json:"created_at"`
	Reason       string      `json:"reason"`
	Provider     string      `json:"provider,omitempty"`
	ExpiresAt    *time.Time  `json:"expires_at,omitempty"`
	TradeNo      string      `json:"trade_no,omitempty"`
	CanPay       bool        `json:"can_pay,omitempty"`
}

type SubsiteCode struct {
	ID         int64       `json:"id"`
	Hint       string      `json:"hint"`
	Amount     json.Number `json:"amount"`
	Status     string      `json:"status"`
	CreatedAt  time.Time   `json:"created_at"`
	CustomerID int64       `json:"customer_id,omitempty"`
	RedeemedAt *time.Time  `json:"redeemed_at,omitempty"`
}

type SubsiteWalletEntry struct {
	ID         int64       `json:"id"`
	CustomerID int64       `json:"customer_id,omitempty"`
	Label      string      `json:"label,omitempty"`
	Kind       string      `json:"kind"`
	Amount     json.Number `json:"amount"`
	Note       string      `json:"note"`
	CreatedAt  time.Time   `json:"created_at"`
}

type SubsiteWallet struct {
	SubsiteRechargeTerms
	Orders       []SubsiteOrder       `json:"orders"`
	OrdersTotal  int64                `json:"orders_total"`
	Entries      []SubsiteWalletEntry `json:"entries"`
	EntriesTotal int64                `json:"entries_total"`
}

type SubsiteCommerce struct {
	PaymentMode          string      `json:"payment_mode"`
	PlatformRate         json.Number `json:"platform_rate"`
	PendingCommissionCNY json.Number `json:"pending_commission_cny"`
	PlatformSalesCNY     json.Number `json:"platform_sales_cny"`
	PlatformSupplyCNY    json.Number `json:"platform_supply_cny"`
	PlatformCreditUSD    json.Number `json:"platform_credit_usd"`
	SubsiteWallet
	MainBalance   json.Number   `json:"main_balance"`
	SupplyBalance json.Number   `json:"supply_balance"`
	RetailCost    json.Number   `json:"retail_cost"`
	SupplyCost    json.Number   `json:"supply_cost"`
	GrossProfit   json.Number   `json:"gross_profit"`
	Codes         []SubsiteCode `json:"codes"`
	CodesTotal    int64         `json:"codes_total"`
}

type SubsiteTransfer struct {
	Amount    json.Number `json:"amount"`
	RequestID string      `json:"request_id"`
	Note      string      `json:"note"`
}

// Customer identity comes from the storefront session, never a request body.
type SubsiteCommerceRepository interface {
	Commerce(context.Context, int64, int) (*SubsiteCommerce, error)
	Wallet(context.Context, int64, int64, int) (*SubsiteWallet, error)
	SubmitOrder(context.Context, int64, int64, SubsiteRecharge, string) (*SubsiteOrder, error)
	ReviewOrder(context.Context, int64, int64, string, string) (int64, error)
	IssueCode(context.Context, int64, json.Number, []byte, string) error
	RedeemCode(context.Context, int64, int64, []byte) (json.Number, error)
	Transfer(context.Context, int64, int64, SubsiteTransfer) (int64, error)
}

func (s *SubsiteService) commerce() SubsiteCommerceRepository {
	return s.repo.(SubsiteCommerceRepository)
}

func (s *SubsiteService) Commerce(ctx context.Context, ownerID int64, page int) (*SubsiteCommerce, error) {
	if page < 1 || page > 1000000 {
		return nil, ErrSubsiteInvalid
	}
	out, err := s.commerce().Commerce(ctx, ownerID, page)
	if err != nil {
		return nil, err
	}
	cfg := s.platformConfig(ctx)
	out.SubsiteRechargeTerms = rechargeTerms(cfg)
	out.PlatformRate = platformRate(cfg)
	return out, nil
}

func (s *SubsiteService) Wallet(ctx context.Context, siteID, customerID int64, page int) (*SubsiteWallet, error) {
	if siteID <= 0 || customerID <= 0 || page < 1 || page > 1000000 {
		return nil, ErrSubsiteInvalid
	}
	out, err := s.commerce().Wallet(ctx, siteID, customerID, page)
	if err != nil {
		return nil, err
	}
	out.SubsiteRechargeTerms = rechargeTerms(s.platformConfig(ctx))
	return out, nil
}

func (s *SubsiteService) SubmitOrder(ctx context.Context, siteID, customerID int64, amountCNY, rate json.Number, reference string) (*SubsiteOrder, error) {
	reference = strings.TrimSpace(reference)
	if siteID <= 0 || customerID <= 0 || reference == "" || !subsiteText(reference, 80) || strings.IndexFunc(reference, unicode.IsControl) >= 0 {
		return nil, ErrSubsiteInvalid
	}
	amount, err := rechargeTerms(s.platformConfig(ctx)).quote(amountCNY, rate)
	if err != nil {
		return nil, err
	}
	return s.commerce().SubmitOrder(ctx, siteID, customerID, amount, reference)
}

func (s *SubsiteService) ReviewOrder(ctx context.Context, ownerID, orderID int64, decision, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if orderID <= 0 || (decision != SubsiteApproved && decision != SubsiteRejected) || (decision == SubsiteRejected && reason == "") || !subsiteText(reason, 200) {
		return 0, ErrSubsiteInvalid
	}
	if decision == SubsiteApproved {
		reason = ""
	}
	return s.commerce().ReviewOrder(ctx, ownerID, orderID, decision, reason)
}

func (s *SubsiteService) IssueCode(ctx context.Context, ownerID int64, amount json.Number) (string, error) {
	if !validSubsiteMoney(amount, false) {
		return "", ErrSubsiteInvalid
	}
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	code := "SC-" + strings.ToUpper(hex.EncodeToString(bytes[:]))
	digest := sha256.Sum256([]byte(code))
	if err := s.commerce().IssueCode(ctx, ownerID, amount, digest[:], code[len(code)-4:]); err != nil {
		return "", err
	}
	return code, nil
}

func (s *SubsiteService) RedeemCode(ctx context.Context, siteID, customerID int64, code string) (json.Number, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if siteID <= 0 || customerID <= 0 || !subsiteCode.MatchString(code) {
		return "", ErrSubsiteCodeInvalid
	}
	digest := sha256.Sum256([]byte(code))
	return s.commerce().RedeemCode(ctx, siteID, customerID, digest[:])
}

func (s *SubsiteService) AdjustBalance(ctx context.Context, ownerID, customerID int64, in SubsiteTransfer) (int64, error) {
	in.Note = strings.TrimSpace(in.Note)
	if customerID <= 0 || !subsiteRequestID.MatchString(in.RequestID) || !validSubsiteMoney(in.Amount, true) || in.Note == "" || !subsiteText(in.Note, 120) {
		return 0, ErrSubsiteInvalid
	}
	return s.commerce().Transfer(ctx, ownerID, customerID, in)
}

func (s *SubsiteService) FundSupply(ctx context.Context, ownerID int64, in SubsiteTransfer) (int64, error) {
	if !subsiteRequestID.MatchString(in.RequestID) || !validSubsiteMoney(in.Amount, false) {
		return 0, ErrSubsiteInvalid
	}
	in.Note = ""
	return s.commerce().Transfer(ctx, ownerID, 0, in)
}

// The existing key service is wired with BillingCacheService as its limit
// invalidator. Invalidate both views only after the SQL transaction commits.
func (s *APIKeyService) InvalidateSubsiteBalance(ctx context.Context, userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if cache, ok := s.rateLimitCacheInvalid.(interface {
		InvalidateUserBalance(context.Context, int64) error
	}); ok {
		_ = cache.InvalidateUserBalance(cacheCtx, userID)
	}
	if s.apiKeyRepo != nil {
		s.InvalidateAuthCacheByUserID(cacheCtx, userID)
	}
}
