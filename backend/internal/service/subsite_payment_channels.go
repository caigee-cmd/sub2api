package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrSubsitePaymentModeChanged = infraerrors.Conflict("SUBSITE_PAYMENT_MODE_CHANGED", "The payment mode changed; refresh and try again")
	ErrSubsitePaymentUnavailable = infraerrors.ServiceUnavailable("SUBSITE_PAYMENT_UNAVAILABLE", "Payment channel unavailable")
	ErrSubsitePaymentConfig      = infraerrors.BadRequest("SUBSITE_PAYMENT_CONFIG_INVALID", "Check the merchant details and keys")
	ErrSubsitePaymentVerify      = infraerrors.ServiceUnavailable("SUBSITE_PAYMENT_VERIFY_FAILED", "Payment could not be confirmed; try again later")
	merchantIdentifier           = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

type subsitePayments struct {
	vault  cipher.AEAD
	origin string
	create func(string, string, map[string]string) (payment.Provider, error)
}

// Keep existing stores usable without payment configuration. Never fall back
// to platform merchants or a key that changes on each application restart.
func ProvideSubsiteService(repo SubsiteRepository, key payment.EncryptionKey) *SubsiteService {
	s := NewSubsiteService(repo)
	if len(key) != payment.AES256KeySize {
		return s
	}
	derived, err := hkdf.Key(sha256.New, []byte(key), nil, "subsite-payment-config-v1", 32)
	if err != nil {
		return s
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return s
	}
	vault, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return s
	}
	p := &subsitePayments{vault: vault, create: provider.CreateProvider}
	// Even if the notification origin is temporarily unset, already created
	// orders can still be verified and settled using the original credentials.
	u, err := url.Parse(strings.TrimSpace(os.Getenv("SUBSITE_PAYMENT_ORIGIN")))
	if err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Path == "" || u.Path == "/") && !u.ForceQuery && u.RawQuery == "" && u.Fragment == "" && len(u.Host) <= 180 {
		p.origin = "https://" + u.Host
	}
	s.payments = p
	return s
}

func (s *SubsiteService) paymentRepo() SubsitePaymentRepository {
	return s.repo.(SubsitePaymentRepository)
}

func (s *SubsiteService) paymentsReady() bool { return s.payments != nil && s.payments.origin != "" }

func (s *SubsiteService) paymentNotifyBase(method string) string {
	if !s.paymentsReady() {
		return ""
	}
	return s.payments.origin + "/api/v1/storefront/payment-notify/" + method + "/"
}

func subsitePaymentMethod(method string) bool {
	return method == payment.TypeAlipay || method == payment.TypeWxpay
}

type SubsiteMerchantHint struct {
	AppID string `json:"app_id"`
	MchID string `json:"mch_id"`
}

type SubsiteChannelView struct {
	SubsiteMerchantHint
	Provider   string `json:"provider"`
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	NotifyURL  string `json:"notify_url"`
}

type SubsiteChannelSettings struct {
	SubsiteRechargeTerms
	PaymentMode        string               `json:"payment_mode"`
	PendingPaymentMode string               `json:"pending_payment_mode"`
	IndependentAllowed bool                 `json:"independent_allowed"`
	PlatformRate       json.Number          `json:"platform_rate"`
	PlatformProviders  []string             `json:"platform_providers"`
	Ready              bool                 `json:"ready"`
	Channels           []SubsiteChannelView `json:"channels"`
}

func (s *SubsiteService) PaymentChannels(ctx context.Context, ownerID int64) (*SubsiteChannelSettings, error) {
	channels, err := s.paymentRepo().PaymentChannels(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	mode, pending, allowed, err := s.paymentRepo().OwnerPaymentMode(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	cfg := s.platformConfig(ctx)
	out := &SubsiteChannelSettings{SubsiteRechargeTerms: rechargeTerms(cfg), Ready: s.paymentsReady(), PaymentMode: mode, PendingPaymentMode: pending, PlatformRate: platformRate(cfg), PlatformProviders: s.platformMethods(ctx, cfg)}
	out.IndependentAllowed = allowed
	for _, method := range []string{payment.TypeAlipay, payment.TypeWxpay} {
		view := SubsiteChannelView{Provider: method, NotifyURL: s.paymentNotifyBase(method)}
		for _, ch := range channels {
			if mode == SubsitePaymentIndependent && ch.PaymentMode == mode && ch.Provider == method {
				_ = json.Unmarshal([]byte(ch.MerchantHint), &view.SubsiteMerchantHint)
				view.Configured = true
				view.Enabled = ch.Enabled
				break
			}
		}
		out.Channels = append(out.Channels, view)
	}
	return out, nil
}

// Only the official gateway's credential fields are configurable. In particular
// the merchant cannot change a gateway URL, notification target, or return URL.
func normalizeSubsiteMerchant(method string, input map[string]string) (map[string]string, error) {
	fields := []string{"appId", "privateKey", "publicKey"}
	if method == payment.TypeWxpay {
		fields = append(fields, "mchId", "apiV3Key", "certSerial", "publicKeyId")
	}
	if len(input) != len(fields) || !subsitePaymentMethod(method) {
		return nil, ErrSubsitePaymentConfig
	}
	config := make(map[string]string, len(fields))
	for _, field := range fields {
		v := strings.TrimSpace(input[field])
		if v == "" || len(v) > 8192 {
			return nil, ErrSubsitePaymentConfig
		}
		switch field {
		case "privateKey", "publicKey":
		case "apiV3Key":
			if len(v) != 32 {
				return nil, ErrSubsitePaymentConfig
			}
		default:
			if !merchantIdentifier.MatchString(v) {
				return nil, ErrSubsitePaymentConfig
			}
		}
		config[field] = v
	}
	p, err := provider.CreateProvider(method, "subsite", config)
	if err != nil {
		return nil, ErrSubsitePaymentConfig
	}
	if a, ok := p.(*provider.Alipay); ok && a.ValidateCredentials() != nil {
		return nil, ErrSubsitePaymentConfig
	}
	return config, nil
}

func merchantBinding(siteID int64, method string) []byte {
	return []byte(fmt.Sprintf("subsite:%d:%s", siteID, method))
}

func (s *SubsiteService) SavePaymentChannel(ctx context.Context, ownerID int64, method string, enabled bool, input map[string]string) error {
	if !subsitePaymentMethod(method) {
		return ErrSubsitePaymentConfig
	}
	if (enabled || input != nil) && !s.paymentsReady() {
		return ErrSubsitePaymentUnavailable
	}
	if input == nil {
		return s.paymentRepo().SetPaymentChannelEnabled(ctx, ownerID, method, enabled)
	}
	site, err := s.ByUser(ctx, ownerID)
	if err != nil {
		return err
	}
	if site == nil || site.Status != SubsiteApproved {
		return ErrSubsiteNotApproved
	}
	config, err := normalizeSubsiteMerchant(method, input)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(config)
	if err != nil {
		return ErrSubsitePaymentConfig
	}
	sealed := s.payments.vault.Seal(nil, nil, plain, merchantBinding(site.ID, method))
	hint, _ := json.Marshal(SubsiteMerchantHint{AppID: config["appId"], MchID: config["mchId"]})
	return s.paymentRepo().SavePaymentChannel(ctx, ownerID, SubsitePaymentChannel{PaymentMode: SubsitePaymentIndependent, SiteID: site.ID, Provider: method, MerchantHint: string(hint), Enabled: enabled, EncryptedConfig: base64.StdEncoding.EncodeToString(sealed)})
}

// Use the same storefront snapshot for the payment mode and the list of
// methods. Checkout rechecks that snapshot under a site lock before inserting.
func (s *SubsiteService) PaymentMethods(ctx context.Context, site *Storefront) ([]string, error) {
	if !s.paymentsReady() {
		return []string{}, nil
	}
	switch site.PaymentMode {
	case SubsitePaymentPlatform:
		return s.platformMethods(ctx, s.platformConfig(ctx)), nil
	case SubsitePaymentIndependent:
		return s.paymentRepo().PaymentMethods(ctx, site.ID)
	default:
		return nil, ErrSubsitePaymentModeChanged
	}
}
