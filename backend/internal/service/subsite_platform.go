package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
)

// A subsite uses the platform's *routing* and credentials. It never creates a
// main-site balance order (which would also credit the wrong wallet).
type platformPaymentSource interface {
	config(context.Context) (*PaymentConfig, error)
	source(context.Context, string) (string, error)
	selectInstance(context.Context, string, string, payment.Strategy, float64) (*payment.InstanceSelection, payment.ChannelLimits, error)
}

type mainSitePayments struct {
	settings *PaymentConfigService
	balancer payment.LoadBalancer
}

func ProvideSubsitePaymentService(repo SubsiteRepository, key payment.EncryptionKey, settings *PaymentConfigService, balancer payment.LoadBalancer) *SubsiteService {
	s := ProvideSubsiteService(repo, key)
	s.platform = mainSitePayments{settings, balancer}
	return s
}

func (m mainSitePayments) config(ctx context.Context) (*PaymentConfig, error) {
	return m.settings.GetPaymentConfig(ctx)
}

func (m mainSitePayments) source(ctx context.Context, method string) (string, error) {
	// Honor explicit visibility and source settings, including when only one
	// enabled instance remains after an administrator disables the other one.
	v, err := m.settings.settingRepo.GetValue(ctx, visibleMethodEnabledSettingKey(method))
	if err != nil {
		return "", err
	}
	if v != "true" {
		return "", nil
	}
	key, err := m.settings.resolveVisibleMethodSourceProviderKey(ctx, method)
	if err != nil {
		return "", err
	}
	inst, err := m.settings.resolveEnabledVisibleMethodInstance(ctx, method)
	if err != nil || inst == nil || (key != "" && key != inst.ProviderKey) {
		return "", err
	}
	if m.settings.pcInstancePaymentCurrency(inst) != "CNY" {
		return "", nil
	}
	return inst.ProviderKey, nil
}

func (m mainSitePayments) selectInstance(ctx context.Context, key, method string, strategy payment.Strategy, amount float64) (*payment.InstanceSelection, payment.ChannelLimits, error) {
	var limits payment.ChannelLimits
	sel, err := m.balancer.SelectInstance(ctx, key, method, strategy, amount)
	if err != nil || sel == nil {
		return nil, limits, ErrSubsitePaymentUnavailable
	}
	id, err := strconv.ParseInt(sel.InstanceID, 10, 64)
	if err != nil {
		return nil, limits, ErrSubsitePaymentUnavailable
	}
	inst, err := m.settings.entClient.PaymentProviderInstance.Get(ctx, id)
	if err != nil || !inst.Enabled || inst.ProviderKey != key || !providerSupportsVisibleMethod(inst, method) {
		return nil, limits, ErrSubsitePaymentUnavailable
	}
	limits = payment.InstanceChannelLimits(inst, method)
	return sel, limits, nil
}

func (s *SubsiteService) platformConfig(ctx context.Context) *PaymentConfig {
	if s.platform == nil {
		return &PaymentConfig{BalanceRechargeMultiplier: defaultBalanceRechargeMultiplier}
	}
	cfg, err := s.platform.config(ctx)
	if err != nil {
		return nil
	}
	return cfg
}

func (s *SubsiteService) platformSource(ctx context.Context, cfg *PaymentConfig, method string) string {
	if !s.paymentsReady() || s.platform == nil || cfg == nil || !cfg.Enabled || cfg.BalanceDisabled || !subsitePaymentMethod(method) || (len(cfg.EnabledTypes) > 0 && !slices.Contains(cfg.EnabledTypes, method)) {
		return ""
	}
	key, err := s.platform.source(ctx, method)
	if err != nil || (key != method && key != payment.TypeEasyPay) {
		return ""
	}
	return key
}

func (s *SubsiteService) platformMethods(ctx context.Context, cfg *PaymentConfig) []string {
	methods := []string{}
	for _, method := range []string{payment.TypeAlipay, payment.TypeWxpay} {
		if s.platformSource(ctx, cfg, method) != "" {
			methods = append(methods, method)
		}
	}
	return methods
}

func platformBinding(siteID int64, method, ref string) []byte {
	return []byte(fmt.Sprintf("subsite-platform:%d:%s:%s", siteID, method, ref))
}

type platformCredentials struct {
	ProviderKey string            `json:"provider_key"`
	Config      map[string]string `json:"config"`
}

func (s *SubsiteService) platformCheckout(ctx context.Context, siteID int64, in SubsiteCheckout, ref string, cfg *PaymentConfig) (*SubsitePaymentChannel, time.Duration, error) {
	key := s.platformSource(ctx, cfg, in.Provider)
	if key == "" {
		return nil, 0, ErrSubsitePaymentUnavailable
	}
	amount, err := in.AmountCNY.Float64()
	if err != nil {
		return nil, 0, ErrSubsiteInvalid
	}
	sel, limits, err := s.platform.selectInstance(ctx, key, in.Provider, payment.Strategy(cfg.LoadBalanceStrategy), amount)
	if err != nil || sel == nil || sel.ProviderKey != key || sel.InstanceID == "" || paymentProviderConfigCurrency(key, sel.Config) != "CNY" {
		return nil, 0, ErrSubsitePaymentUnavailable
	}
	if (limits.SingleMin > 0 && amount < limits.SingleMin) || (limits.SingleMax > 0 && amount > limits.SingleMax) {
		return nil, 0, ErrSubsiteRechargeUnavailable
	}
	config := maps.Clone(sel.Config)
	if len(config) == 0 {
		return nil, 0, ErrSubsitePaymentUnavailable
	}
	if key == payment.TypeEasyPay {
		if gatewayOrigin(config["apiBase"]) == "" {
			return nil, 0, ErrSubsitePaymentUnavailable
		}
		config["paymentMode"] = "popup"
		// EasyPay requires defaults at construction; the per-order values override both.
		config["notifyUrl"] = s.paymentNotifyBase(in.Provider) + ref
		config["returnUrl"] = s.payments.origin
	} else if key == payment.TypeAlipay {
		config["paymentMode"] = "redirect"
	}
	p, err := provider.CreateProvider(key, sel.InstanceID, config)
	if err != nil {
		return nil, 0, ErrSubsitePaymentUnavailable
	}
	if a, ok := p.(*provider.Alipay); ok && a.ValidateCredentials() != nil {
		return nil, 0, ErrSubsitePaymentUnavailable
	}
	raw, err := json.Marshal(platformCredentials{key, config})
	if err != nil {
		return nil, 0, ErrSubsitePaymentUnavailable
	}
	sealed := s.payments.vault.Seal(nil, nil, raw, platformBinding(siteID, in.Provider, ref))
	ttl := subsiteCheckoutTTL
	if cfg.OrderTimeoutMin > 0 && cfg.OrderTimeoutMin < int(ttl/time.Minute) {
		ttl = time.Duration(cfg.OrderTimeoutMin) * time.Minute
	}
	return &SubsitePaymentChannel{SiteID: siteID, Provider: in.Provider, PaymentMode: SubsitePaymentPlatform,
		PlatformRate: platformRate(cfg), PlatformInstanceID: sel.InstanceID, EncryptedConfig: base64.StdEncoding.EncodeToString(sealed),
		CustomerDailyLimit: cfg.DailyLimit, InstanceDailyLimit: limits.DailyLimit, MaxPendingOrders: cfg.MaxPendingOrders}, ttl, nil
}

func gatewayOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return "https://" + u.Host
}
