//go:build unit

package service

import (
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

// Exercise real SDK key parsing, checkout signing and callback verification;
// only HTTP calls to the payment processors are replaced in these tests.
type checkoutRecorder struct {
	SubsiteRepository
	SubsitePaymentRepository
	mode             string
	ch               SubsitePaymentChannel
	order            SubsitePaymentOrder
	result           payment.QueryOrderResponse
	credits, queries int
}

func (r *checkoutRecorder) ByUser(context.Context, int64) (*Subsite, error) {
	return &Subsite{ID: 10, Status: SubsiteApproved}, nil
}

func (r *checkoutRecorder) SavePaymentChannel(_ context.Context, _ int64, ch SubsitePaymentChannel) error {
	ch.ID = r.ch.ID + 1
	r.ch = ch
	return nil
}

func (r *checkoutRecorder) PaymentChannels(context.Context, int64) ([]SubsitePaymentChannel, error) {
	return []SubsitePaymentChannel{r.ch}, nil
}

func (r *checkoutRecorder) PaymentMode(context.Context, int64) (string, error) { return r.mode, nil }
func (r *checkoutRecorder) OwnerPaymentMode(context.Context, int64) (string, string, bool, error) {
	return r.mode, "", true, nil
}
func (r *checkoutRecorder) PaymentByRequest(context.Context, int64, int64, string) (*SubsitePaymentOrder, error) {
	if r.order.ID > 0 {
		return &r.order, nil
	}
	return nil, nil
}
func (r *checkoutRecorder) CreatePaymentOrder(_ context.Context, site, customer int64, amount SubsiteRecharge, method, req, ref string, expiry time.Time, platform *SubsitePaymentChannel) (*SubsitePaymentOrder, error) {
	if platform != nil {
		r.ch = *platform
		r.ch.ID = 1
	}
	r.order = SubsitePaymentOrder{SiteID: site, Channel: r.ch, Created: true, SubsiteOrder: SubsiteOrder{PaymentMode: r.mode, ID: 73, Provider: method, CustomerID: customer, Reference: ref, Status: "pending", ExpiresAt: &expiry, PriceCNY: amount.PriceCNY, CreditUSD: amount.CreditUSD}}
	return &r.order, nil
}

func (r *checkoutRecorder) SetPaymentCheckout(context.Context, int64, string, string) error {
	return nil
}

func (r *checkoutRecorder) PaymentOrderByReference(context.Context, string) (*SubsitePaymentOrder, error) {
	return &r.order, nil
}

func (r *checkoutRecorder) CustomerPaymentOrder(context.Context, int64, int64, int64) (*SubsitePaymentOrder, error) {
	return &r.order, nil
}

func (r *checkoutRecorder) SettlePaymentOrder(_ context.Context, id int64, ref, trade string, fen int64) (int64, error) {
	if id != 1 || ref != r.order.Reference || trade != "123456789" || fen != 7001 {
		return 0, ErrSubsiteOrderConflict
	}
	r.credits++
	return 117, nil
}

type checkoutTestProvider struct {
	payment.Provider
	repo *checkoutRecorder
}

func (p checkoutTestProvider) QueryOrder(_ context.Context, ref string) (*payment.QueryOrderResponse, error) {
	p.repo.queries++
	return &p.repo.result, nil
}

func (p checkoutTestProvider) CreatePayment(ctx context.Context, in payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	if p.ProviderKey() == payment.TypeWxpay {
		return &payment.CreatePaymentResponse{QRCode: "weixin://wxpay/bizpayurl?pr=test"}, nil
	}
	return p.Provider.CreatePayment(ctx, in)
}

func testMerchantPair(t *testing.T) (*rsa.PrivateKey, map[string]string) {
	t.Helper()
	merchant, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	platform, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	secret, err := x509.MarshalPKCS8PrivateKey(merchant)
	require.NoError(t, err)
	pub, err := x509.MarshalPKIXPublicKey(&platform.PublicKey)
	require.NoError(t, err)
	return platform, map[string]string{"appId": "2026100000000123", "privateKey": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})), "publicKey": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}))}
}

func checkoutFixture(t *testing.T, method string, config map[string]string) (*SubsiteService, *checkoutRecorder, *SubsitePaymentOrder) {
	t.Helper()
	t.Setenv("SUBSITE_ROOT_DOMAIN", "example.test")
	t.Setenv("SUBSITE_PAYMENT_ORIGIN", "https://payments.example.test/")
	repo := &checkoutRecorder{mode: SubsitePaymentIndependent}
	s := ProvideSubsiteService(repo, make([]byte, 32))
	create := s.payments.create
	s.payments.create = func(method, id string, c map[string]string) (payment.Provider, error) {
		p, err := create(method, id, c)
		return checkoutTestProvider{p, repo}, err
	}
	ctx := context.Background()
	require.NoError(t, s.SavePaymentChannel(ctx, 1, method, true, config))
	require.NotContains(t, repo.ch.EncryptedConfig, "PRIVATE KEY")
	settings, err := s.PaymentChannels(ctx, 1)
	require.NoError(t, err)
	raw, err := json.Marshal(settings)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "KEY")
	require.NotContains(t, string(raw), repo.ch.EncryptedConfig)
	o, err := s.Checkout(ctx, &StorefrontUser{SiteID: 10, ID: 30}, "shop.example.test", SubsiteCheckout{PaymentMode: SubsitePaymentIndependent, AmountCNY: "70.01", RechargeRate: "1", Provider: method, RequestID: "request123"})
	require.NoError(t, err)
	require.Zero(t, o.CustomerID)
	require.Empty(t, o.Channel)
	repo.result = payment.QueryOrderResponse{OrderID: o.Reference, TradeNo: "123456789", Status: payment.ProviderStatusPaid, TotalFen: 7001, Currency: "CNY", Metadata: map[string]string{"app_id": config["appId"]}}
	return s, repo, o
}

func checkoutSign(t *testing.T, key *rsa.PrivateKey, message string) string {
	t.Helper()
	hash := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(sig)
}

func TestSubsitePaymentAlipay(t *testing.T) {
	platform, config := testMerchantPair(t)
	s, r, o := checkoutFixture(t, payment.TypeAlipay, config)
	u, err := url.Parse(o.PayURL)
	require.NoError(t, err)
	require.Equal(t, "openapi.alipay.com", u.Host)
	require.Equal(t, "https://shop.example.test/?payment=73", u.Query().Get("return_url"))
	require.Equal(t, "https://payments.example.test/api/v1/storefront/payment-notify/alipay/"+o.Reference, u.Query().Get("notify_url"))
	require.Contains(t, u.Query().Get("biz_content"), `"total_amount":"70.01"`)
	require.Contains(t, u.Query().Get("biz_content"), `"time_expire":`)
	ctx := context.Background()
	// Change the active account after checkout. The previous order must still
	// verify with its original merchant, even for a delayed notification.
	oldApp := config["appId"]
	config["appId"] = "2026100000000124"
	require.NoError(t, s.SavePaymentChannel(ctx, 1, "alipay", true, config))
	past := time.Now().Add(-time.Minute)
	r.order.ExpiresAt = &past
	view, _, err := s.CustomerPayment(ctx, &StorefrontUser{SiteID: 10, ID: 30}, 73, false)
	require.NoError(t, err)
	require.Empty(t, view.PayURL)
	raw := func(app, amount string) string {
		fields := url.Values{"app_id": {app}, "out_trade_no": {o.Reference}, "total_amount": {amount}, "trade_no": {"123456789"}, "trade_status": {"TRADE_SUCCESS"}}
		signature := checkoutSign(t, platform, fields.Encode())
		fields.Set("sign_type", "RSA2")
		fields.Set("sign", signature)
		return fields.Encode()
	}
	notify := func(body string) error {
		_, _, err := s.NotifyPayment(ctx, "alipay", o.Reference, body, nil, false)
		return err
	}
	good := raw(oldApp, "70.01")
	for _, invalid := range []string{strings.Replace(good, "70.01", "80.01", 1), raw(oldApp, "0.01"), raw(config["appId"], "70.01"), good + "&total_amount=70.01"} {
		require.ErrorIs(t, notify(invalid), ErrSubsitePaymentVerify)
	}
	require.Zero(t, r.queries)
	saved := r.result
	for _, change := range []func(*payment.QueryOrderResponse){
		func(q *payment.QueryOrderResponse) { q.OrderID = "different" }, func(q *payment.QueryOrderResponse) { q.TotalFen = 7000 },
		func(q *payment.QueryOrderResponse) { q.TradeNo = "another" }, func(q *payment.QueryOrderResponse) { q.Currency = "USD" },
		func(q *payment.QueryOrderResponse) { q.Status = payment.ProviderStatusPending },
	} {
		change(&r.result)
		require.ErrorIs(t, notify(good), ErrSubsitePaymentVerify)
		r.result = saved
	}
	require.Zero(t, r.credits)
	require.NoError(t, notify(good))
	require.NoError(t, notify(good))
	require.Equal(t, 1, r.credits)
}

func TestSubsitePaymentWxpay(t *testing.T) {
	platform, config := testMerchantPair(t)
	config["mchId"] = "1001234567"
	config["appId"] = "wx1234567890abcdef"
	config["publicKeyId"] = "PUB_KEY_ID_12345678"
	config["certSerial"] = "AABBCCDD"
	config["apiV3Key"] = strings.Repeat("k", 32)
	s, r, o := checkoutFixture(t, payment.TypeWxpay, config)
	require.NotEmpty(t, o.QRCode)
	r.result.Metadata = map[string]string{"appid": config["appId"], "mchid": config["mchId"], "currency": "CNY", "trade_state": "SUCCESS"}
	block, err := aes.NewCipher([]byte(config["apiV3Key"]))
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	notify := func(mch string) error {
		tx := fmt.Sprintf(`{"appid":%q,"mchid":%q,"out_trade_no":%q,"trade_state":"SUCCESS","transaction_id":"123456789","amount":{"total":7001,"currency":"CNY"}}`, config["appId"], mch, o.Reference)
		nonce := make([]byte, gcm.NonceSize())
		rand.Read(nonce)
		iv := base64.RawURLEncoding.EncodeToString(nonce)[:12]
		encrypted := gcm.Seal(nil, []byte(iv), []byte(tx), []byte("transaction"))
		body := fmt.Sprintf(`{"event_type":"TRANSACTION.SUCCESS","resource_type":"encrypt-resource","resource":{"algorithm":"AEAD_AES_256_GCM","ciphertext":%q,"nonce":%q,"associated_data":"transaction"}}`, base64.StdEncoding.EncodeToString(encrypted), iv)
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		headers := map[string]string{"Wechatpay-Serial": config["publicKeyId"], "Wechatpay-Nonce": "notify", "Wechatpay-Timestamp": ts, "Wechatpay-Signature": checkoutSign(t, platform, ts+"\nnotify\n"+body+"\n")}
		_, _, err := s.NotifyPayment(context.Background(), "wxpay", o.Reference, body, headers, false)
		return err
	}
	require.ErrorIs(t, notify("123"), ErrSubsitePaymentVerify)
	require.Zero(t, r.queries)
	r.result.Metadata["currency"] = "USD"
	require.ErrorIs(t, notify(config["mchId"]), ErrSubsitePaymentVerify)
	require.Zero(t, r.credits)
	r.result.Metadata["currency"] = "CNY"
	require.NoError(t, notify(config["mchId"]))
	require.Equal(t, 1, r.credits)
}

func TestSubsitePaymentRequiresStableKeyAndHTTPS(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		origin string
		key    payment.EncryptionKey
	}{
		{"https://payments.example.test", nil},
		{"http://payments.example.test", make([]byte, 32)},
		{"https://payments.example.test/callback?redirect=1", make([]byte, 32)},
	} {
		t.Setenv("SUBSITE_PAYMENT_ORIGIN", tc.origin)
		s := ProvideSubsiteService(&checkoutRecorder{}, tc.key)
		methods, err := s.PaymentMethods(ctx, &Storefront{ID: 10, PaymentMode: SubsitePaymentPlatform})
		require.NoError(t, err)
		require.Empty(t, methods)
		require.ErrorIs(t, s.SavePaymentChannel(ctx, 1, "alipay", true, nil), ErrSubsitePaymentUnavailable)
	}
}
