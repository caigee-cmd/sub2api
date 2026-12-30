//go:build unit

package repository

import (
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// Keep all traffic inside this test. Only the external cashier is simulated.
type cashierTransport struct {
	reference string
	amount    string
}

func (c *cashierTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "cashier.example.test" || req.URL.Path != "/api.php" ||
		req.URL.Query().Get("out_trade_no") != c.reference || c.reference == "" {
		return nil, fmt.Errorf("unexpected payment request")
	}
	body := fmt.Sprintf(`{"code":1,"status":1,"pid":"1001","type":"wxpay","currency":"CNY","money":"%s","trade_no":"123456789","out_trade_no":"%s"}`, c.amount, c.reference)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

func TestSubsitePlatformCheckoutToReversal(t *testing.T) {
	t.Setenv("SUBSITE_ROOT_DOMAIN", "example.test")
	t.Setenv("SUBSITE_PAYMENT_ORIGIN", "https://pay.example.test")
	cashier := &cashierTransport{amount: "4.99"}
	previous := http.DefaultTransport
	http.DefaultTransport = cashier
	t.Cleanup(func() { http.DefaultTransport = previous })
	db, _ := commerceFixture(t)
	for _, name := range []string{"071_add_usage_billing_dedup.sql", "073_add_usage_billing_dedup_archive.sql"} {
		m, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.Exec(string(m))
		require.NoError(t, err)
	}
	_, err := db.Exec(`
		UPDATE subsites SET payment_mode='platform',supply_balance=0 WHERE id=1;
		UPDATE subsite_rates SET retail=2 WHERE site_id=1;
		CREATE TEMP TABLE settings(id bigserial PRIMARY KEY, key text UNIQUE,value text,updated_at timestamptz DEFAULT now());
		INSERT INTO settings(key,value) VALUES ('payment_enabled','true'),('ENABLED_PAYMENT_TYPES','wxpay'),
			('payment_visible_method_wxpay_enabled','true'),('BALANCE_RECHARGE_MULTIPLIER','0.2');
		CREATE TEMP TABLE payment_orders(provider_instance_id text,pay_amount numeric,status text,paid_at timestamptz,
			created_at timestamptz DEFAULT now(),expires_at timestamptz);
		CREATE TEMP TABLE payment_provider_instances(id bigint PRIMARY KEY,provider_key text,name text DEFAULT 'test',
			config text,supported_types text,enabled boolean DEFAULT true,payment_mode text DEFAULT 'popup',
			sort_order int DEFAULT 0,limits text DEFAULT '{}',refund_enabled boolean DEFAULT false,
			allow_user_refund boolean DEFAULT false,created_at timestamptz DEFAULT now(),updated_at timestamptz DEFAULT now());
		INSERT INTO payment_provider_instances(id,provider_key,supported_types,config) VALUES
			(15,'easypay','wxpay','{"apiBase":"https://cashier.example.test","pid":"1001","pkey":"test-only"}')`)
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	settings := service.NewPaymentConfigService(client, NewSettingRepository(client), nil)
	repo := NewSubsiteRepository(db)
	s := service.ProvideSubsitePaymentService(repo, make([]byte, 32), settings, payment.NewDefaultLoadBalancer(client, nil))
	ctx := context.Background()
	u := &service.StorefrontUser{SiteID: 1, ID: 11}
	buy := service.SubsiteCheckout{PaymentMode: "platform", AmountCNY: "5", RechargeRate: "0.2", Provider: "wxpay", RequestID: "flow-test-0001"}
	o, err := s.Checkout(ctx, u, "orion.example.test", buy)
	require.NoError(t, err)
	require.Equal(t, "1.00", o.CreditUSD.String())
	cashier.reference = o.Reference
	link, err := url.Parse(o.PayURL)
	require.NoError(t, err)
	require.Equal(t, "https://pay.example.test/api/v1/storefront/payment-notify/wxpay/"+o.Reference, link.Query().Get("notify_url"))
	form := url.Values{"money": {"5.00"}, "pid": {"1001"}, "out_trade_no": {o.Reference}, "type": {"wxpay"}, "trade_no": {"123456789"}, "trade_status": {"TRADE_SUCCESS"}}
	form.Set("sign", fmt.Sprintf("%x", md5.Sum([]byte(form.Encode()+"test-only"))))
	notify := func() error {
		_, _, err := s.NotifyPayment(ctx, "wxpay", o.Reference, form.Encode(), nil, true)
		return err
	}
	check := func(balance, available, frozen float64) {
		t.Helper()
		var actual float64
		require.NoError(t, db.QueryRow(`SELECT balance FROM users WHERE id=3`).Scan(&actual))
		require.Equal(t, balance, actual)
		report, err := s.OwnerSettlements(ctx, 1, 1)
		require.NoError(t, err)
		av, err := report.AvailableCNY.Float64()
		require.NoError(t, err)
		fr, err := report.FrozenCNY.Float64()
		require.NoError(t, err)
		require.Equal(t, available, av)
		require.Equal(t, frozen, fr)
	}
	require.ErrorIs(t, notify(), service.ErrSubsitePaymentVerify)
	check(0, 0, 0)
	cashier.amount = "5.00"
	require.NoError(t, notify())
	require.NoError(t, notify())
	_, _, err = s.CustomerPayment(ctx, u, o.ID, true)
	require.NoError(t, err)
	check(1, 0, 0)
	key, _, err := repo.CreateCustomerKey(ctx, 3, 11, 1, "sk-shop")
	require.NoError(t, err)
	_, err = NewUsageBillingRepository(nil, db).Apply(ctx, &service.UsageBillingCommand{
		RequestID: "flow-usage", APIKeyID: key, UserID: 3, BalanceCost: 0.8,
		SubsiteSale: &service.SubsiteSale{SiteID: 1, CustomerID: 11, GroupID: 1, BaseCost: 0.4, SupplyCost: 0.4},
	})
	require.NoError(t, err)
	check(0.2, 2, 0)
	require.NoError(t, s.RequestPayout(ctx, 1, service.SubsitePayoutRequest{AmountCNY: "2", RequestID: "flow-payout", Note: "Test"}))
	check(0.2, 0, 2)
	_, err = s.ReverseOrder(ctx, 4, 1, o.ID, service.SubsiteReversal{Kind: "refund", Reason: "Test", Proof: "fixture-proof"})
	require.NoError(t, err)
	require.NoError(t, notify())
	check(-0.8, 0, 0)
}
