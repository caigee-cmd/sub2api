package service

import (
	"context"
	"math"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	SubsitePaymentPlatform    = "platform"
	SubsitePaymentIndependent = "independent"
	SubsiteApproved           = "approved"
	SubsiteRejected           = "rejected"
	SubsiteAgreementVersion   = "v1"
)

var (
	ErrSubsiteInvalid           = infraerrors.BadRequest("SUBSITE_INVALID", "Invalid subsite details")
	ErrSubsiteSlugInvalid       = infraerrors.BadRequest("SUBSITE_SLUG_INVALID", "Invalid or reserved subdomain")
	ErrSubsiteSlugTaken         = infraerrors.Conflict("SUBSITE_SLUG_TAKEN", "Subdomain already in use")
	ErrSubsiteConflict          = infraerrors.Conflict("SUBSITE_CONFLICT", "Application already submitted or reviewed")
	ErrSubsiteNotApproved       = infraerrors.Forbidden("SUBSITE_NOT_APPROVED", "Subsite has not been approved")
	ErrSubsiteRateInvalid       = infraerrors.BadRequest("SUBSITE_RATE_INVALID", "Rates must be positive, at most 100, with up to four decimal places")
	ErrSubsiteGroupInvalid      = infraerrors.BadRequest("SUBSITE_GROUP_INVALID", "Invalid, duplicate, unavailable or missing group")
	ErrSubsiteBelowSupply       = infraerrors.BadRequest("SUBSITE_BELOW_SUPPLY", "Retail rate may not be lower than supply rate")
	ErrSubsiteAgreementRequired = infraerrors.BadRequest("SUBSITE_AGREEMENT_REQUIRED", "Accept the current operating agreement to apply")
	ErrSubsitePricingRequired   = infraerrors.Conflict("SUBSITE_PRICING_REQUIRED", "Confirm retail rates for active groups before publishing")
	ErrSubsiteLogoInvalid       = infraerrors.BadRequest("SUBSITE_LOGO_INVALID", "Use an HTTPS logo URL or a PNG up to 256 by 256 pixels and 300 KiB")
	subsiteSlug                 = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,30}[a-z0-9]$`)
)

type Subsite struct {
	// Populated only by the administrator's inbox query.
	Paused              bool          `json:"paused,omitempty"`
	OpenPayouts         int64         `json:"open_payouts,omitempty"`
	AbnormalOrders      int64         `json:"abnormal_orders,omitempty"`
	AgreementVersion    string        `json:"agreement_version"`
	AgreementAcceptedAt *time.Time    `json:"agreement_accepted_at,omitempty"`
	PricingConfirmed    bool          `json:"pricing_confirmed"`
	LogoURL             string        `json:"logo_url,omitempty"`
	PaymentMode         string        `json:"payment_mode"`
	PendingPaymentMode  string        `json:"pending_payment_mode"`
	PaymentModeRevision int64         `json:"payment_mode_revision"`
	ID                  int64         `json:"id"`
	UserID              int64         `json:"user_id"`
	Name                string        `json:"name"`
	Slug                string        `json:"slug"`
	Contact             string        `json:"contact"`
	Note                string        `json:"note"`
	Status              string        `json:"status"`
	Reason              string        `json:"reason"`
	Support             string        `json:"support"`
	Announcement        string        `json:"announcement"`
	Rates               []SubsiteRate `json:"rates"`
}

type SubsiteGroup struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type SubsiteRate struct {
	GroupID   int64   `json:"group_id"`
	GroupName string  `json:"group_name"`
	Supply    float64 `json:"supply"`
	Retail    float64 `json:"retail"`
}

type SubsiteApplication struct {
	AgreementVersion string `json:"agreement_version"`
	PaymentMode      string `json:"payment_mode"`
	LogoURL          string `json:"logo_url"`
	Name             string `json:"name"`
	Slug             string `json:"slug"`
	Contact          string `json:"contact"`
	Note             string `json:"note"`
}

type subsiteSettingsScope uint8

const (
	allSubsiteSettings subsiteSettingsScope = iota
	subsiteBrandOnly
	subsitePricingOnly
)

// Scope is selected by the endpoint, never by the JSON payload.
func (in SubsiteSettings) UpdatesBrand() bool   { return in.scope != subsitePricingOnly }
func (in SubsiteSettings) UpdatesPricing() bool { return in.scope != subsiteBrandOnly }

type SubsiteSettings struct {
	scope        subsiteSettingsScope
	Name         string          `json:"name"`
	Support      string          `json:"support"`
	Announcement string          `json:"announcement"`
	Rates        []SubsiteRetail `json:"rates"`
}

type SubsiteRetail struct {
	GroupID        int64    `json:"group_id"`
	Retail         float64  `json:"retail"`
	ExpectedSupply *float64 `json:"expected_supply,omitempty"`
}

type SubsiteReview struct {
	Decision string          `json:"decision"`
	Reason   string          `json:"reason"`
	Rates    []SubsiteSupply `json:"rates"`
}

type SubsitePaymentModeReview struct {
	PaymentMode         string `json:"payment_mode"`
	PaymentModeRevision int64  `json:"payment_mode_revision"`
	Decision            string `json:"decision"`
}

type SubsiteSupply struct {
	GroupID int64   `json:"group_id"`
	Supply  float64 `json:"supply"`
}

type SubsiteRepository interface {
	SubsiteCustomerRepository
	ByUser(context.Context, int64) (*Subsite, error)
	List(context.Context) ([]Subsite, []SubsiteGroup, error)
	Apply(context.Context, int64, SubsiteApplication) (*Subsite, error)
	Review(context.Context, int64, SubsiteReview) (*Subsite, error)
	ReviewPaymentMode(context.Context, int64, SubsitePaymentModeReview) (*Subsite, error)
	UpdateSettings(context.Context, int64, SubsiteSettings) (*Subsite, error)
}

type SubsiteService struct {
	repo     SubsiteRepository
	payments *subsitePayments
	platform platformPaymentSource
}

func NewSubsiteService(repo SubsiteRepository) *SubsiteService { return &SubsiteService{repo: repo} }

func (s *SubsiteService) ByUser(ctx context.Context, userID int64) (*Subsite, error) {
	return s.repo.ByUser(ctx, userID)
}

func (s *SubsiteService) List(ctx context.Context) ([]Subsite, []SubsiteGroup, error) {
	return s.repo.List(ctx)
}

func validSubsitePaymentMode(mode string) bool {
	return mode == SubsitePaymentPlatform || mode == SubsitePaymentIndependent
}

func (s *SubsiteService) SetPaymentMode(ctx context.Context, ownerID int64, mode string) error {
	if ownerID <= 0 || !validSubsitePaymentMode(mode) {
		return ErrSubsiteInvalid
	}
	return s.paymentRepo().SetPaymentMode(ctx, ownerID, mode)
}

func (s *SubsiteService) ReviewPaymentMode(ctx context.Context, siteID int64, in SubsitePaymentModeReview) (*Subsite, error) {
	if siteID <= 0 || !validSubsitePaymentMode(in.PaymentMode) || in.PaymentModeRevision <= 0 ||
		(in.Decision != SubsiteApproved && in.Decision != SubsiteRejected) {
		return nil, ErrSubsiteInvalid
	}
	return s.repo.ReviewPaymentMode(ctx, siteID, in)
}

func validSubsiteSlug(slug string) bool {
	switch slug {
	case "cn", "www", "api", "admin", "app", "auth", "cdn", "dashboard", "docs", "mail", "smtp", "imap", "support", "status", "billing", "pay", "login", "register", "console", "static", "assets", "dev", "test", "staging", "caiai", "caiaiu", "localhost", "gateway", "store", "proxy", "relay", "origin", "ns1", "ns2":
		return false
	}
	if !subsiteSlug.MatchString(slug) || strings.HasPrefix(slug, "xn--") || primaryHost(slug+"."+StorefrontRoot()) {
		return false
	}
	for _, reserved := range strings.Split(os.Getenv("SUBSITE_RESERVED_SLUGS"), ",") {
		if strings.EqualFold(strings.TrimSpace(reserved), slug) {
			return false
		}
	}
	return true
}

func subsiteText(value string, maxChars int) bool {
	return !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= maxChars
}

func (s *SubsiteService) Apply(ctx context.Context, userID int64, in SubsiteApplication) (*Subsite, error) {
	in.Name, in.Slug = strings.TrimSpace(in.Name), strings.TrimSpace(in.Slug)
	in.Contact, in.Note = strings.TrimSpace(in.Contact), strings.TrimSpace(in.Note)
	if in.Name == "" || in.Contact == "" || !subsiteText(in.Name, 32) || !subsiteText(in.Contact, 80) || !subsiteText(in.Note, 300) {
		return nil, ErrSubsiteInvalid
	}
	if !validSubsiteSlug(in.Slug) {
		return nil, ErrSubsiteSlugInvalid
	}
	if in.AgreementVersion != SubsiteAgreementVersion {
		return nil, ErrSubsiteAgreementRequired
	}
	if in.PaymentMode == "" {
		in.PaymentMode = SubsitePaymentPlatform
	}
	if !validSubsitePaymentMode(in.PaymentMode) {
		return nil, ErrSubsiteInvalid
	}
	logo, err := normalizeSubsiteLogo(in.LogoURL)
	if err != nil {
		return nil, err
	}
	in.LogoURL = logo
	return s.repo.Apply(ctx, userID, in)
}

func validateSubsiteRate(seen map[int64]bool, id int64, value float64) error {
	if id <= 0 || seen[id] {
		return ErrSubsiteGroupInvalid
	}
	if value <= 0 || value > 100 || math.Round(value*10000)/10000 != value {
		return ErrSubsiteRateInvalid
	}
	seen[id] = true
	return nil
}

func (s *SubsiteService) Review(ctx context.Context, siteID int64, in SubsiteReview) (*Subsite, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if !subsiteText(in.Reason, 200) {
		return nil, ErrSubsiteInvalid
	}
	switch in.Decision {
	case SubsiteApproved:
		if len(in.Rates) == 0 {
			return nil, ErrSubsiteGroupInvalid
		}
		seen := make(map[int64]bool, len(in.Rates))
		for _, rate := range in.Rates {
			if err := validateSubsiteRate(seen, rate.GroupID, rate.Supply); err != nil {
				return nil, err
			}
		}
	case SubsiteRejected:
		if in.Reason == "" || len(in.Rates) != 0 {
			return nil, ErrSubsiteInvalid
		}
	default:
		return nil, ErrSubsiteInvalid
	}
	return s.repo.Review(ctx, siteID, in)
}

func (s *SubsiteService) UpdateSettings(ctx context.Context, userID int64, in SubsiteSettings) (*Subsite, error) {
	return s.updateSettings(ctx, userID, in, allSubsiteSettings)
}

func (s *SubsiteService) UpdateBrand(ctx context.Context, userID int64, in SubsiteSettings) (*Subsite, error) {
	in.Rates = nil
	return s.updateSettings(ctx, userID, in, subsiteBrandOnly)
}

func (s *SubsiteService) UpdatePricing(ctx context.Context, userID int64, in SubsiteSettings) (*Subsite, error) {
	return s.updateSettings(ctx, userID, SubsiteSettings{Rates: in.Rates}, subsitePricingOnly)
}

func (s *SubsiteService) updateSettings(ctx context.Context, userID int64, in SubsiteSettings, scope subsiteSettingsScope) (*Subsite, error) {
	in.scope = scope
	if in.UpdatesBrand() {
		in.Name, in.Support, in.Announcement = strings.TrimSpace(in.Name), strings.TrimSpace(in.Support), strings.TrimSpace(in.Announcement)
		if in.Name == "" || !subsiteText(in.Name, 32) || !subsiteText(in.Support, 80) || !subsiteText(in.Announcement, 300) {
			return nil, ErrSubsiteInvalid
		}
	}
	if in.UpdatesPricing() {
		if len(in.Rates) == 0 {
			return nil, ErrSubsiteGroupInvalid
		}
		seen := make(map[int64]bool, len(in.Rates))
		for _, rate := range in.Rates {
			if err := validateSubsiteRate(seen, rate.GroupID, rate.Retail); err != nil {
				return nil, err
			}
		}
	}
	return s.repo.UpdateSettings(ctx, userID, in)
}
