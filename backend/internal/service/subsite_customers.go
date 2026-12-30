package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrSubsiteInvite       = infraerrors.BadRequest("SUBSITE_INVITE_INVALID", "Invitation is invalid, expired or already redeemed")
	ErrSubsiteMemberExists = infraerrors.Conflict("SUBSITE_ALREADY_JOINED", "You already belong to this site")
	ErrSubsiteCustomer     = infraerrors.NotFound("SUBSITE_CUSTOMER_NOT_FOUND", "Customer not found")
	ErrSubsiteAccess       = infraerrors.Forbidden("SUBSITE_ACCESS_DENIED", "Site or group unavailable for this membership")
)

// Only return the private label chosen by this owner; never join account or
// credential details into an owner's reports.
type SubsiteCustomer struct {
	Email      string     `json:"email,omitempty"`
	Balance    *float64   `json:"balance,omitempty"`
	ID         int64      `json:"id"`
	Label      string     `json:"label"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	KeyCount   int64      `json:"key_count"`
	LastUsedAt *time.Time `json:"last_used_at"`
	SubsiteUsageSummary
}

type SubsiteMembership struct {
	ID           int64          `json:"id"`
	SiteName     string         `json:"site_name"`
	Support      string         `json:"support"`
	Announcement string         `json:"announcement"`
	Status       string         `json:"status"`
	Groups       []SubsiteGroup `json:"groups"`
	KeyCount     int64          `json:"key_count"`
}

type SubsiteUsageSummary struct {
	Requests   int64   `json:"requests"`
	Tokens     int64   `json:"tokens"`
	ActualCost float64 `json:"actual_cost"`
}

type SubsiteUsageEntry struct {
	ID            int64     `json:"id"`
	CustomerID    int64     `json:"customer_id"`
	CustomerLabel string    `json:"customer_label"`
	Model         string    `json:"model"`
	CreatedAt     time.Time `json:"created_at"`
	InputTokens   int64     `json:"input_tokens"`
	OutputTokens  int64     `json:"output_tokens"`
	CacheTokens   int64     `json:"cache_tokens"`
	ActualCost    float64   `json:"actual_cost"`
}

type SubsiteReportQuery struct {
	Days       int    `form:"days,default=30"`
	Page       int    `form:"page,default=1" json:"page"`
	PageSize   int    `form:"page_size,default=20" json:"page_size"`
	Search     string `form:"search"`
	CustomerID int64  `form:"customer_id"`
}

func (q SubsiteReportQuery) Valid() bool {
	return (q.Days == 7 || q.Days == 30 || q.Days == 90) && q.Page > 0 && q.Page <= 1000000 && q.PageSize > 0 && q.PageSize <= 100 && q.CustomerID >= 0 && subsiteText(q.Search, 80)
}

type SubsiteCustomerPage struct {
	Items    []SubsiteCustomer `json:"items"`
	Total    int64             `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
}

type SubsiteUsagePage struct {
	Items         []SubsiteUsageEntry `json:"items"`
	Total         int64               `json:"total"`
	Page          int                 `json:"page"`
	PageSize      int                 `json:"page_size"`
	Summary       SubsiteUsageSummary `json:"summary"`
	CustomerLabel string              `json:"customer_label,omitempty"`
}

// SubsiteKeyBilling is a request-scoped snapshot for storefront accounts only.
// A legacy invitation belongs to a main account and has no storefront pricing.
type SubsiteKeyBilling struct {
	SiteID, CustomerID, GroupID    int64
	Slug, CustomDomain             string
	Retail, Supply                 float64
	CustomerBalance, SupplyBalance float64
	PlatformBalance                float64
}

type SubsiteCustomerRepository interface {
	PreviewInvite(ctx context.Context, userID int64, digest []byte) (string, string, error)
	SetCustomerLabel(ctx context.Context, ownerID, customerID int64, label string) error
	CreateCustomerKey(ctx context.Context, userID, membershipID, groupID int64, key string) (int64, string, error)
	CustomerKeyAccess(ctx context.Context, keyID, userID, groupID int64) (*SubsiteKeyBilling, bool, error)
	IssueInvite(ctx context.Context, ownerID int64, label string, digest []byte) (time.Time, error)
	RedeemInvite(ctx context.Context, userID int64, digest []byte) (int64, string, error)
	Memberships(ctx context.Context, userID int64) ([]SubsiteMembership, error)
	Customers(ctx context.Context, ownerID int64, query SubsiteReportQuery) (*SubsiteCustomerPage, error)
	SetCustomerStatus(ctx context.Context, ownerID, customerID int64, status string) error
	OwnerUsage(ctx context.Context, ownerID int64, query SubsiteReportQuery) (*SubsiteUsagePage, error)
	MemberUsage(ctx context.Context, userID, membershipID int64, query SubsiteReportQuery) (*SubsiteUsagePage, error)
}

func (s *SubsiteService) IssueInvite(ctx context.Context, ownerID int64, label string) (string, time.Time, error) {
	label = strings.TrimSpace(label)
	if label == "" || !subsiteText(label, 40) {
		return "", time.Time{}, ErrSubsiteInvalid
	}
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(bytes[:])
	digest := sha256.Sum256([]byte(token))
	expires, err := s.repo.IssueInvite(ctx, ownerID, label, digest[:])
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

func inviteDigest(token string) ([]byte, error) {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return nil, ErrSubsiteInvite
	}
	digest := sha256.Sum256([]byte(token))
	return digest[:], nil
}

func (s *SubsiteService) Join(ctx context.Context, userID int64, token string) (int64, string, error) {
	digest, err := inviteDigest(token)
	if err != nil {
		return 0, "", err
	}
	return s.repo.RedeemInvite(ctx, userID, digest)
}

func (s *SubsiteService) PreviewInvite(ctx context.Context, userID int64, token string) (string, string, error) {
	digest, err := inviteDigest(token)
	if err != nil {
		return "", "", err
	}
	return s.repo.PreviewInvite(ctx, userID, digest)
}

func (s *SubsiteService) SetCustomerLabel(ctx context.Context, ownerID, customerID int64, label string) (string, error) {
	label = strings.TrimSpace(label)
	if customerID <= 0 || label == "" || !subsiteText(label, 40) {
		return "", ErrSubsiteInvalid
	}
	if err := s.repo.SetCustomerLabel(ctx, ownerID, customerID, label); err != nil {
		return "", err
	}
	return label, nil
}

func (s *SubsiteService) Memberships(ctx context.Context, userID int64) ([]SubsiteMembership, error) {
	return s.repo.Memberships(ctx, userID)
}

func (s *SubsiteService) Customers(ctx context.Context, ownerID int64, q SubsiteReportQuery) (*SubsiteCustomerPage, error) {
	if !q.Valid() {
		return nil, ErrSubsiteInvalid
	}
	q.Search = strings.TrimSpace(q.Search)
	return s.repo.Customers(ctx, ownerID, q)
}

func (s *SubsiteService) SetCustomerStatus(ctx context.Context, ownerID, customerID int64, status string) error {
	if customerID <= 0 || (status != "active" && status != "paused") {
		return ErrSubsiteInvalid
	}
	return s.repo.SetCustomerStatus(ctx, ownerID, customerID, status)
}

func (s *SubsiteService) OwnerUsage(ctx context.Context, ownerID int64, q SubsiteReportQuery) (*SubsiteUsagePage, error) {
	if !q.Valid() {
		return nil, ErrSubsiteInvalid
	}
	return s.repo.OwnerUsage(ctx, ownerID, q)
}

func (s *SubsiteService) MemberUsage(ctx context.Context, userID, membershipID int64, q SubsiteReportQuery) (*SubsiteUsagePage, error) {
	if membershipID <= 0 || !q.Valid() {
		return nil, ErrSubsiteInvalid
	}
	q.CustomerID = membershipID
	return s.repo.MemberUsage(ctx, userID, membershipID, q)
}
