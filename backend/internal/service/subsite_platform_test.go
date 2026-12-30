//go:build unit

package service

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestSubsiteBalanceRecharge(t *testing.T) {
	cfg := &PaymentConfig{BalanceRechargeMultiplier: 0.15, SubscriptionUSDToCNYRate: 9.75, MinAmount: 1, MaxAmount: 100}
	terms := rechargeTerms(cfg)
	require.Equal(t, json.Number("0.15"), terms.RechargeRate)
	require.Equal(t, json.Number("6.66666666"), platformRate(cfg))
	for _, tc := range []struct{ paid, want string }{{"100", "15.00"}, {"70.01", "10.50"}, {"1", "0.15"}, {"10.20", "1.53"}} {
		amount, err := terms.quote(json.Number(tc.paid), "0.15")
		require.NoError(t, err)
		require.Equal(t, tc.want, amount.CreditUSD.String())
		require.True(t, amount.Matches(json.Number(tc.paid)))
	}
	for _, bad := range []json.Number{"", "0", "-0.01", "1.234", "0.99", "100.01", "1e2", "1000001"} {
		_, err := terms.quote(bad, "0.15")
		require.Error(t, err)
	}
	_, err := terms.quote("10", "0.16")
	require.ErrorIs(t, err, ErrSubsiteRechargeRateChanged)
	_, err = rechargeTerms(nil).quote("10", "0.15")
	require.ErrorIs(t, err, ErrSubsiteRechargeUnavailable)
	cfg.MinAmount = 0
	_, err = rechargeTerms(cfg).quote("0.01", "0.15")
	require.ErrorIs(t, err, ErrSubsiteRechargeUnavailable)
}

type subsitePlatformFixture struct {
	cfg      *PaymentConfig
	instance payment.InstanceSelection
	limits   payment.ChannelLimits
}

func (f *subsitePlatformFixture) config(context.Context) (*PaymentConfig, error) { return f.cfg, nil }
func (f *subsitePlatformFixture) source(context.Context, string) (string, error) {
	return f.instance.ProviderKey, nil
}
func (f *subsitePlatformFixture) selectInstance(context.Context, string, string, payment.Strategy, float64) (*payment.InstanceSelection, payment.ChannelLimits, error) {
	return &f.instance, f.limits, nil
}

func TestSubsitePlatformBalanceCheckout(t *testing.T) {
	t.Setenv("SUBSITE_ROOT_DOMAIN", "example.test")
	t.Setenv("SUBSITE_PAYMENT_ORIGIN", "https://payments.example.test")
	ctx := context.Background()
	r := &checkoutRecorder{mode: SubsitePaymentPlatform}
	s := ProvideSubsiteService(r, make([]byte, 32))
	f := &subsitePlatformFixture{cfg: &PaymentConfig{Enabled: true, EnabledTypes: []string{"wxpay"}, OrderTimeoutMin: 10, BalanceRechargeMultiplier: 0.15}, instance: payment.InstanceSelection{InstanceID: "9", ProviderKey: payment.TypeEasyPay, Config: map[string]string{"apiBase": "https://cashier.example.test/pay", "pid": "1001", "pkey": "demo-secret"}}}
	s.platform = f
	create := s.payments.create
	s.payments.create = func(method, id string, config map[string]string) (payment.Provider, error) {
		p, err := create(method, id, config)
		return checkoutTestProvider{p, r}, err
	}
	view, err := s.PaymentChannels(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"wxpay"}, view.PlatformProviders)
	raw, err := json.Marshal(view)
	require.NoError(t, err)
	for _, private := range []string{"demo-secret", "cashier.example.test", "1001"} {
		require.NotContains(t, string(raw), private)
	}
	in := SubsiteCheckout{PaymentMode: SubsitePaymentPlatform, AmountCNY: "70.01", RechargeRate: "0.15", Provider: payment.TypeWxpay, RequestID: "new-charge-123"}
	user := &StorefrontUser{SiteID: 10, ID: 30}
	buy := func() (*SubsitePaymentOrder, error) { return s.Checkout(ctx, user, "shop.example.test", in) }
	in.PaymentMode = SubsitePaymentIndependent
	_, err = buy()
	require.ErrorIs(t, err, ErrSubsitePaymentModeChanged)
	in.PaymentMode = SubsitePaymentPlatform
	f.cfg.Enabled = false
	_, err = buy()
	require.ErrorIs(t, err, ErrSubsitePaymentUnavailable)
	f.cfg.Enabled = true
	f.limits.SingleMax = 70
	_, err = buy()
	require.ErrorIs(t, err, ErrSubsiteRechargeUnavailable)
	f.limits.SingleMax = 80
	require.Zero(t, r.order.ID)
	o, err := buy()
	require.NoError(t, err)
	require.Equal(t, json.Number("10.50"), o.CreditUSD)
	require.Equal(t, "https://cashier.example.test", o.CheckoutOrigin)
	require.WithinDuration(t, time.Now().Add(10*time.Minute), *o.ExpiresAt, 2*time.Second)
	u, err := url.Parse(o.PayURL)
	require.NoError(t, err)
	require.Equal(t, "/pay/submit.php", u.Path)
	require.Equal(t, "70.01", u.Query().Get("money"))
	require.Equal(t, "https://payments.example.test/api/v1/storefront/payment-notify/wxpay/"+o.Reference, u.Query().Get("notify_url"))
	require.Empty(t, o.Channel)
	require.NotContains(t, o.PayURL, "demo-secret")
	copied := r.order
	copied.Reference = "SS123"
	_, err = s.orderGateway(&copied)
	require.ErrorIs(t, err, ErrSubsitePaymentUnavailable)
	copied = r.order
	copied.SiteID = 2
	copied.Channel.SiteID = 2
	_, err = s.orderGateway(&copied)
	require.ErrorIs(t, err, ErrSubsitePaymentUnavailable)
	// The customer retries after a mode change, rate change and key rotation.
	r.mode = SubsitePaymentIndependent
	f.cfg.Enabled = false
	f.cfg.BalanceRechargeMultiplier = 1
	f.instance.Config["pkey"] = "rotated"
	other, err := buy()
	require.NoError(t, err)
	require.Equal(t, o.PayURL, other.PayURL)
	in.AmountCNY = "71"
	_, err = buy()
	require.ErrorIs(t, err, ErrSubsiteRequestConflict)
	form := url.Values{"money": {"70.01"}, "pid": {"1001"}, "out_trade_no": {o.Reference}, "type": {"wxpay"}, "trade_no": {"123456789"}, "trade_status": {"TRADE_SUCCESS"}}
	sig := fmt.Sprintf("%x", md5.Sum([]byte(form.Encode()+"demo-secret")))
	form.Set("sign", sig)
	notify := func() (string, error) {
		_, key, err := s.NotifyPayment(ctx, "wxpay", o.Reference, form.Encode(), nil, true)
		return key, err
	}
	r.result = payment.QueryOrderResponse{OrderID: o.Reference, TradeNo: "123456789", Status: payment.ProviderStatusPaid, TotalFen: 7001, Currency: "CNY", Metadata: map[string]string{"pid": "1001", "query_pid": "1002"}}
	_, err = notify()
	require.ErrorIs(t, err, ErrSubsitePaymentVerify)
	r.result.Metadata["query_pid"] = "1001"
	r.result.TotalFen = 7000
	_, err = notify()
	require.ErrorIs(t, err, ErrSubsitePaymentVerify)
	require.Zero(t, r.credits)
	r.result.TotalFen = 7001
	key, err := notify()
	require.NoError(t, err)
	require.Equal(t, payment.TypeEasyPay, key)
	_, err = notify()
	require.NoError(t, err)
	require.Equal(t, 1, r.credits)
}
