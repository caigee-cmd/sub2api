package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrStorefrontUnavailable = infraerrors.NotFound("STOREFRONT_NOT_FOUND", "Storefront unavailable")
	ErrStorefrontLogin       = infraerrors.Unauthorized("STOREFRONT_LOGIN_INVALID", "Invalid email or password")
	ErrStorefrontSession     = infraerrors.Unauthorized("STOREFRONT_SESSION_INVALID", "Sign in again")
	ErrStorefrontEmail       = infraerrors.Conflict("STOREFRONT_EMAIL_TAKEN", "Email already registered")
	ErrStorefrontClosed      = infraerrors.Forbidden("STOREFRONT_REGISTRATION_CLOSED", "Registration is closed")
	ErrStorefrontDomain      = infraerrors.Conflict("STOREFRONT_DOMAIN_UNVERIFIED", "Domain ownership could not be verified")
	domainLabel              = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

func StorefrontHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
func StorefrontRoot() string {
	if root := strings.TrimSpace(os.Getenv("SUBSITE_ROOT_DOMAIN")); root != "" {
		return StorefrontHost(root)
	}
	return "caiaiu.com"
}
func primaryHost(host string) bool {
	switch host {
	case "localhost", "127.0.0.1", "::1", "caiaiu.com", "www.caiaiu.com", "api.caiaiu.com", "cn.caiaiu.com", "sub2api.xmark.cloud":
		return true
	}
	for _, v := range strings.Split(os.Getenv("SUBSITE_PRIMARY_HOSTS"), ",") {
		if host == StorefrontHost(strings.TrimSpace(v)) {
			return true
		}
	}
	return host == StorefrontRoot()
}

// A configured gateway uses an explicit origin allowlist, without a per-request database lookup.
func IsPrimarySiteHost(host string) bool {
	host = StorefrontHost(host)
	return primaryHost(host) || (os.Getenv("SUBSITE_PRIMARY_HOSTS") == "" && !strings.HasSuffix(host, "."+StorefrontRoot()))
}
func StorefrontSlug(host string) string {
	host = StorefrontHost(host)
	slug, ok := strings.CutSuffix(host, "."+StorefrontRoot())
	if !ok || !validSubsiteSlug(slug) {
		return ""
	}
	return slug
}
func MatchesSubsiteHost(host, slug, verifiedDomain string) bool {
	host = StorefrontHost(host)
	return (slug != "" && StorefrontSlug(host) == slug) || (verifiedDomain != "" && host == verifiedDomain && validCustomDomain(host))
}
func validCustomDomain(v string) bool {
	if os.Getenv("SUBSITE_PRIMARY_HOSTS") == "" || len(v) > 253 || !strings.Contains(v, ".") || net.ParseIP(v) != nil || primaryHost(v) || strings.HasSuffix(v, "."+StorefrontRoot()) || strings.HasSuffix(v, ".localhost") || strings.HasSuffix(v, ".caiaiu.com") {
		return false
	}
	for _, label := range strings.Split(v, ".") {
		if !domainLabel.MatchString(label) {
			return false
		}
	}
	return true
}
func publicAsset(v string) bool {
	if v == "" {
		return true
	}
	u, e := url.Parse(v)
	return e == nil && len(v) <= 1024 && u.Scheme == "https" && u.User == nil && u.Hostname() != ""
}

type StoreSettings struct {
	SubsiteOperationStatus
	PaymentMode         string `json:"payment_mode"`
	PricingConfirmed    bool   `json:"pricing_confirmed"`
	Published           bool   `json:"published"`
	RegistrationOpen    bool   `json:"registration_open"`
	LogoURL             string `json:"logo_url"`
	PaymentInstructions string `json:"payment_instructions"`
	PaymentQRURL        string `json:"payment_qr_url"`
	CustomDomain        string `json:"custom_domain"`
	DomainToken         string `json:"domain_token"`
	Verified            bool   `json:"verified"`
	Host                string `json:"host"`
}
type StorefrontRate struct {
	GroupID   int64   `json:"group_id"`
	GroupName string  `json:"group_name"`
	Retail    float64 `json:"retail"`
}
type Storefront struct {
	RechargeOpen        bool             `json:"recharge_open"`
	PaymentMode         string           `json:"payment_mode"`
	ID                  int64            `json:"-"`
	Name                string           `json:"name"`
	Slug                string           `json:"slug"`
	LogoURL             string           `json:"logo_url"`
	Support             string           `json:"support"`
	Announcement        string           `json:"announcement"`
	RegistrationOpen    bool             `json:"registration_open"`
	PaymentInstructions string           `json:"payment_instructions"`
	PaymentQRURL        string           `json:"payment_qr_url"`
	Available           bool             `json:"available"`
	Rates               []StorefrontRate `json:"rates"`
}
type StorefrontUser struct {
	ID      int64   `json:"id"`
	SiteID  int64   `json:"-"`
	UserID  int64   `json:"-"`
	Email   string  `json:"email"`
	Balance float64 `json:"balance"`
}
type StorefrontKey struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	GroupID   int64     `json:"group_id"`
	MaskedKey string    `json:"masked_key"`
	CreatedAt time.Time `json:"created_at"`
}
type StorefrontRepository interface {
	StoreSettings(context.Context, int64) (*StoreSettings, error)
	SaveStore(context.Context, int64, StoreSettings) error
	VerifyStore(context.Context, int64, string, string) error
	ResolveStore(context.Context, string, string, bool) (*Storefront, error)
	StoreAccount(context.Context, int64, string) (int64, string, error)
	NewStoreAccount(context.Context, int64, string, string, string) (int64, error)
	StartStoreSession(context.Context, int64, int64, string, string, []byte) error
	StoreSession(context.Context, int64, string, []byte) (*StorefrontUser, error)
	EndStoreSession(context.Context, []byte) error
	ChangeStorePassword(context.Context, int64, string, string, []byte) error
	StoreKeys(context.Context, int64, int64) ([]StorefrontKey, error)
}

func (s *SubsiteService) store() StorefrontRepository { return s.repo.(StorefrontRepository) }
func (s *SubsiteService) StoreSettings(ctx context.Context, uid int64) (*StoreSettings, error) {
	return s.store().StoreSettings(ctx, uid)
}
func (s *SubsiteService) SaveStore(ctx context.Context, uid int64, in StoreSettings) (*StoreSettings, error) {
	in.CustomDomain = strings.ToLower(strings.TrimSpace(in.CustomDomain))
	in.PaymentInstructions = strings.TrimSpace(in.PaymentInstructions)
	if !publicAsset(in.PaymentQRURL) || !subsiteText(in.PaymentInstructions, 500) || (in.CustomDomain != "" && !validCustomDomain(in.CustomDomain)) {
		return nil, ErrSubsiteInvalid
	}
	logo, err := normalizeSubsiteLogo(in.LogoURL)
	if err != nil {
		return nil, err
	}
	in.LogoURL = logo
	in.DomainToken = "store-verification=" + randomStoreToken()
	if err := s.store().SaveStore(ctx, uid, in); err != nil {
		return nil, err
	}
	return s.StoreSettings(ctx, uid)
}
func (s *SubsiteService) VerifyStore(ctx context.Context, uid int64) (*StoreSettings, error) {
	in, err := s.StoreSettings(ctx, uid)
	if err != nil {
		return nil, err
	}
	if !validCustomDomain(in.CustomDomain) || in.DomainToken == "" {
		return nil, ErrSubsiteInvalid
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	txt, err := net.DefaultResolver.LookupTXT(check, "_store."+in.CustomDomain+".")
	if err != nil || !slices.Contains(txt, in.DomainToken) {
		return nil, ErrStorefrontDomain
	}
	if err = s.store().VerifyStore(ctx, uid, in.CustomDomain, in.DomainToken); err != nil {
		return nil, err
	}
	return s.StoreSettings(ctx, uid)
}
func (s *SubsiteService) ResolveStore(ctx context.Context, host string) (*Storefront, error) {
	return s.resolveStore(ctx, host, true)
}

// Only /site needs the logo. Wallet, usage and account requests should not
// transfer up to 400 KiB of inline image data from PostgreSQL on every call.
func (s *SubsiteService) ResolveStoreAccess(ctx context.Context, host string) (*Storefront, error) {
	return s.resolveStore(ctx, host, false)
}

func (s *SubsiteService) resolveStore(ctx context.Context, host string, includeLogo bool) (*Storefront, error) {
	host = StorefrontHost(host)
	slug := StorefrontSlug(host)
	if slug == "" && !validCustomDomain(host) {
		return nil, ErrStorefrontUnavailable
	}
	return s.store().ResolveStore(ctx, slug, host, includeLogo)
}

const StoreSessionSeconds = 7 * 24 * 3600

func randomStoreToken() string {
	var data [32]byte
	rand.Read(data[:])
	return base64.RawURLEncoding.EncodeToString(data[:])
}
func storeDigest(v string) []byte { sum := sha256.Sum256([]byte(v)); return sum[:] }
func validStorePassword(v string) bool {
	return len(v) >= 8 && len(v) <= 72 && strings.TrimSpace(v) != ""
}
func (s *SubsiteService) StoreLogin(ctx context.Context, site *Storefront, host, email, password string, register bool) (*StorefrontUser, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 || !validStorePassword(password) {
		return nil, "", ErrSubsiteInvalid
	}
	var id int64
	var hash string
	if register {
		if !site.RegistrationOpen {
			return nil, "", ErrStorefrontClosed
		}
		val, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return nil, "", err
		}
		hash = string(val)
		id, err = s.store().NewStoreAccount(ctx, site.ID, email, hash, randomStoreToken()+"@store.invalid")
		if err != nil {
			return nil, "", err
		}
	} else {
		id, hash, err = s.store().StoreAccount(ctx, site.ID, email)
		if err != nil {
			return nil, "", err
		}
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
			return nil, "", ErrStorefrontLogin
		}
	}
	token := randomStoreToken()
	host = StorefrontHost(host)
	if err = s.store().StartStoreSession(ctx, site.ID, id, host, hash, storeDigest(token)); err != nil {
		return nil, "", err
	}
	user, err := s.StoreSession(ctx, site.ID, host, token)
	return user, token, err
}
func (s *SubsiteService) StoreSession(ctx context.Context, siteID int64, host, token string) (*StorefrontUser, error) {
	if len(token) != 43 {
		return nil, ErrStorefrontSession
	}
	return s.store().StoreSession(ctx, siteID, StorefrontHost(host), storeDigest(token))
}
func (s *SubsiteService) EndStoreSession(ctx context.Context, token string) error {
	return s.store().EndStoreSession(ctx, storeDigest(token))
}
func (s *SubsiteService) ChangeStorePassword(ctx context.Context, user *StorefrontUser, token, old, next string) error {
	if !validStorePassword(next) {
		return ErrSubsiteInvalid
	}
	id, hash, err := s.store().StoreAccount(ctx, user.SiteID, user.Email)
	if err != nil {
		return err
	}
	if user.ID != id || bcrypt.CompareHashAndPassword([]byte(hash), []byte(old)) != nil {
		return ErrSubsiteAccess
	}
	val, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.store().ChangeStorePassword(ctx, id, hash, string(val), storeDigest(token))
}
func (s *SubsiteService) StoreKeys(ctx context.Context, user *StorefrontUser) ([]StorefrontKey, error) {
	return s.store().StoreKeys(ctx, user.ID, user.UserID)
}
