package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrSubsitePayoutConflict   = infraerrors.Conflict("SUBSITE_PAYOUT_CONFLICT", "Payout no longer available for this decision")
	ErrSubsiteProofUsed        = infraerrors.Conflict("SUBSITE_PROOF_USED", "External reference already recorded")
	ErrSubsiteReversalConflict = infraerrors.Conflict("SUBSITE_REVERSAL_CONFLICT", "Order cannot be reversed")
)

type SubsitePayoutRequest struct {
	RequestID string      `json:"request_id"`
	AmountCNY json.Number `json:"amount_cny"`
	Note      string      `json:"note"`
}

type SubsitePayoutReview struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Proof    string `json:"proof"`
}

type SubsiteReversal struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	Proof  string `json:"proof"`
}

type SubsitePayout struct {
	ID         int64       `json:"id"`
	AmountCNY  json.Number `json:"amount_cny"`
	Status     string      `json:"status"`
	Note       string      `json:"note"`
	Reason     string      `json:"reason"`
	Proof      string      `json:"proof"`
	CreatedAt  time.Time   `json:"created_at"`
	ReviewedAt *time.Time  `json:"reviewed_at,omitempty"`
	PaidAt     *time.Time  `json:"paid_at,omitempty"`
}

type SubsiteFinancePage[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

type SubsiteSettlementReport struct {
	SubsiteFinancePage[SubsitePayout]
	AvailableCNY json.Number `json:"available_cny"`
	FrozenCNY    json.Number `json:"frozen_cny"`
	PaidCNY      json.Number `json:"paid_cny"`
	EarnedCNY    json.Number `json:"earned_cny"`
	ReversedCNY  json.Number `json:"reversed_cny"`
	DebtCNY      json.Number `json:"debt_cny"`
}

type SubsiteAdminOrder struct {
	SubsiteOrder
	Abnormal              bool        `json:"abnormal"`
	ReversedAt            *time.Time  `json:"reversed_at,omitempty"`
	ReversalReason        string      `json:"reversal_reason,omitempty"`
	ReversalProof         string      `json:"reversal_proof,omitempty"`
	ReversedCommissionCNY json.Number `json:"reversed_commission_cny,omitempty"`
}

type SubsiteFinanceRepository interface {
	Settlements(context.Context, int64, int64, int) (*SubsiteSettlementReport, error)
	RequestPayout(context.Context, int64, SubsitePayoutRequest) error
	ReviewPayout(context.Context, int64, int64, int64, SubsitePayoutReview) error
	AdminOrders(context.Context, int64, int, string, string) (*SubsiteFinancePage[SubsiteAdminOrder], error)
	AdminPaymentOrder(context.Context, int64, int64) (*SubsitePaymentOrder, error)
	ReverseOrder(context.Context, int64, int64, int64, SubsiteReversal) (int64, error)
}

func (s *SubsiteService) finance() SubsiteFinanceRepository {
	return s.repo.(SubsiteFinanceRepository)
}

func (s *SubsiteService) OwnerSettlements(ctx context.Context, ownerID int64, page int) (*SubsiteSettlementReport, error) {
	if ownerID <= 0 || page < 1 || page > 1000000 {
		return nil, ErrSubsiteInvalid
	}
	return s.finance().Settlements(ctx, ownerID, 0, page)
}

func (s *SubsiteService) AdminSettlements(ctx context.Context, siteID int64, page int) (*SubsiteSettlementReport, error) {
	if siteID <= 0 || page < 1 || page > 1000000 {
		return nil, ErrSubsiteInvalid
	}
	return s.finance().Settlements(ctx, 0, siteID, page)
}

func validFinanceText(v string) bool {
	return v != "" && subsiteText(v, 120) && strings.IndexFunc(v, unicode.IsControl) < 0
}

func (s *SubsiteService) RequestPayout(ctx context.Context, ownerID int64, in SubsitePayoutRequest) error {
	in.Note = strings.TrimSpace(in.Note)
	if ownerID <= 0 || !subsiteRequestID.MatchString(in.RequestID) || !validSubsiteMoney(in.AmountCNY, false) || !validFinanceText(in.Note) {
		return ErrSubsiteInvalid
	}
	return s.finance().RequestPayout(ctx, ownerID, in)
}

func (s *SubsiteService) ReviewPayout(ctx context.Context, adminID, siteID, id int64, in SubsitePayoutReview) error {
	in.Reason, in.Proof = strings.TrimSpace(in.Reason), strings.TrimSpace(in.Proof)
	valid := in.Decision == SubsiteApproved && in.Reason == "" && in.Proof == "" ||
		in.Decision == SubsiteRejected && validFinanceText(in.Reason) && in.Proof == "" ||
		in.Decision == "paid" && validFinanceText(in.Proof) && in.Reason == ""
	if !valid || adminID <= 0 || siteID <= 0 || id <= 0 {
		return ErrSubsiteInvalid
	}
	return s.finance().ReviewPayout(ctx, adminID, siteID, id, in)
}

func (s *SubsiteService) AdminOrders(ctx context.Context, siteID int64, page int, filter, search string) (*SubsiteFinancePage[SubsiteAdminOrder], error) {
	search = strings.TrimSpace(search)
	if siteID <= 0 || page < 1 || page > 1000000 || !subsiteText(search, 128) {
		return nil, ErrSubsiteInvalid
	}
	switch filter {
	case "all", "pending", "abnormal", "reversed":
		return s.finance().AdminOrders(ctx, siteID, page, filter, search)
	default:
		return nil, ErrSubsiteInvalid
	}
}

func (s *SubsiteService) SyncAdminPayment(ctx context.Context, siteID, orderID int64) (*SubsiteOrder, int64, error) {
	if siteID <= 0 || orderID <= 0 {
		return nil, 0, ErrSubsiteInvalid
	}
	o, err := s.finance().AdminPaymentOrder(ctx, siteID, orderID)
	if err != nil {
		return nil, 0, err
	}
	if o.Status != "pending" {
		return &o.SubsiteOrder, 0, nil
	}
	affected, err := s.syncPayment(ctx, o)
	return &o.SubsiteOrder, affected, err
}

func (s *SubsiteService) ReverseOrder(ctx context.Context, adminID, siteID, orderID int64, in SubsiteReversal) (int64, error) {
	in.Proof, in.Reason = strings.TrimSpace(in.Proof), strings.TrimSpace(in.Reason)
	if adminID <= 0 || siteID <= 0 || orderID <= 0 || (in.Kind != "refund" && in.Kind != "chargeback") ||
		!validFinanceText(in.Proof) || !validFinanceText(in.Reason) {
		return 0, ErrSubsiteInvalid
	}
	return s.finance().ReverseOrder(ctx, adminID, siteID, orderID, in)
}
