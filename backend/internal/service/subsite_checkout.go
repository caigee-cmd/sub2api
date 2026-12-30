package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
)

const subsiteCheckoutTTL = 30 * time.Minute

var subsitePaymentReference = regexp.MustCompile(`^SS[0-9a-f]{30}$`)

type SubsiteCheckout struct {
	PaymentMode  string      `json:"payment_mode"`
	AmountCNY    json.Number `json:"amount_cny"`
	RechargeRate json.Number `json:"recharge_rate"`
	Provider     string      `json:"provider"`
	RequestID    string      `json:"request_id"`
}

type subsiteGateway struct {
	payment.Provider
	SubsiteMerchantHint
	pid, origin string
}

func (s *SubsiteService) orderGateway(o *SubsitePaymentOrder) (*subsiteGateway, error) {
	ch := o.Channel
	if s.payments == nil || !subsitePaymentMethod(o.Provider) || ch.Provider != o.Provider || ch.SiteID != o.SiteID || ch.ID <= 0 || ch.PaymentMode != o.PaymentMode {
		return nil, ErrSubsitePaymentUnavailable
	}
	sealed, err := base64.StdEncoding.DecodeString(ch.EncryptedConfig)
	if err != nil {
		return nil, ErrSubsitePaymentUnavailable
	}
	binding := merchantBinding(o.SiteID, o.Provider)
	key := o.Provider
	switch o.PaymentMode {
	case SubsitePaymentPlatform:
		binding = platformBinding(o.SiteID, o.Provider, o.Reference)
	case SubsitePaymentIndependent:
	default:
		return nil, ErrSubsitePaymentUnavailable
	}
	plain, err := s.payments.vault.Open(nil, nil, sealed, binding)
	if err != nil {
		return nil, ErrSubsitePaymentUnavailable
	}
	var config map[string]string
	if o.PaymentMode == SubsitePaymentPlatform {
		var pinned platformCredentials
		if json.Unmarshal(plain, &pinned) != nil || (pinned.ProviderKey != o.Provider && pinned.ProviderKey != payment.TypeEasyPay) {
			return nil, ErrSubsitePaymentUnavailable
		}
		key, config = pinned.ProviderKey, pinned.Config
	} else if json.Unmarshal(plain, &config) != nil {
		return nil, ErrSubsitePaymentUnavailable
	}
	if key != payment.TypeEasyPay && config["appId"] == "" {
		return nil, ErrSubsitePaymentUnavailable
	}
	if key == payment.TypeAlipay {
		config["paymentMode"] = "redirect"
	}
	gateway, err := s.payments.create(key, strconv.FormatInt(ch.ID, 10), config)
	if err != nil {
		return nil, ErrSubsitePaymentUnavailable
	}
	return &subsiteGateway{Provider: gateway, SubsiteMerchantHint: SubsiteMerchantHint{AppID: config["appId"], MchID: config["mchId"]}, pid: strings.TrimSpace(config["pid"]), origin: gatewayOrigin(config["apiBase"])}, nil
}

func checkoutView(o *SubsitePaymentOrder) *SubsitePaymentOrder {
	view := &SubsitePaymentOrder{SubsiteOrder: o.SubsiteOrder}
	view.CustomerID, view.TradeNo, view.Label = 0, "", ""
	if o.Status == "pending" && o.ExpiresAt != nil && time.Now().Before(*o.ExpiresAt) {
		view.PayURL, view.QRCode = o.PayURL, o.QRCode
		if o.PaymentMode == SubsitePaymentPlatform && o.PayURL != "" {
			view.CheckoutOrigin = gatewayOrigin(o.PayURL)
		}
		view.CanPay = o.PayURL != "" || o.QRCode != ""
	}
	return view
}

func (s *SubsiteService) Checkout(ctx context.Context, user *StorefrontUser, host string, in SubsiteCheckout) (*SubsitePaymentOrder, error) {
	if !subsitePaymentMethod(in.Provider) || !subsiteRequestID.MatchString(in.RequestID) || !validSubsiteMoney(in.AmountCNY, false) || user == nil || user.SiteID <= 0 || user.ID <= 0 {
		return nil, ErrSubsiteInvalid
	}
	// ResolveStore has already matched this host to the session's site. Never
	// accept a merchant-provided or customer-provided return URL in the body.
	host = StorefrontHost(host)
	if StorefrontSlug(host) == "" && !validCustomDomain(host) {
		return nil, ErrSubsiteAccess
	}
	repo := s.paymentRepo()
	previous, err := repo.PaymentByRequest(ctx, user.SiteID, user.ID, in.RequestID)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		if !(SubsiteRecharge{PriceCNY: in.AmountCNY}).Matches(previous.PriceCNY) || previous.Provider != in.Provider || previous.PaymentMode != in.PaymentMode {
			return nil, ErrSubsiteRequestConflict
		}
		return checkoutView(previous), nil
	}
	if !s.paymentsReady() {
		return nil, ErrSubsitePaymentUnavailable
	}
	mode, err := repo.PaymentMode(ctx, user.SiteID)
	if err != nil {
		return nil, err
	}
	if mode != in.PaymentMode {
		return nil, ErrSubsitePaymentModeChanged
	}
	cfg := s.platformConfig(ctx)
	amount, err := rechargeTerms(cfg).quote(in.AmountCNY, in.RechargeRate)
	if err != nil {
		return nil, err
	}
	var nonce [15]byte
	rand.Read(nonce[:])
	ref := "SS" + hex.EncodeToString(nonce[:])
	var platform *SubsitePaymentChannel
	ttl := subsiteCheckoutTTL
	if mode == SubsitePaymentPlatform {
		platform, ttl, err = s.platformCheckout(ctx, user.SiteID, in, ref, cfg)
		if err != nil {
			return nil, err
		}
	}
	o, err := repo.CreatePaymentOrder(ctx, user.SiteID, user.ID, amount, in.Provider, in.RequestID, ref, time.Now().Add(ttl), platform)
	if err != nil {
		return nil, err
	}
	if !o.Created {
		return checkoutView(o), nil
	}
	gateway, err := s.orderGateway(o)
	if err != nil {
		return nil, err
	}
	returnURL := "https://" + host + "/?payment=" + strconv.FormatInt(o.ID, 10)
	createCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	subject := "余额充值 " + o.Reference
	result, err := gateway.CreatePayment(createCtx, payment.CreatePaymentRequest{
		OrderID: o.Reference, Amount: o.PriceCNY.String(), Subject: subject, PaymentType: o.Provider,
		NotifyURL: s.paymentNotifyBase(o.Provider) + o.Reference, ReturnURL: returnURL, ExpiresAt: o.ExpiresAt,
	})
	if err != nil || result == nil {
		return nil, ErrSubsitePaymentUnavailable
	}
	switch gateway.ProviderKey() {
	case payment.TypeEasyPay:
		u, err := url.Parse(result.PayURL)
		if err != nil || gateway.origin == "" || gatewayOrigin(result.PayURL) != gateway.origin || !strings.HasSuffix(u.Path, "/submit.php") {
			return nil, ErrSubsitePaymentUnavailable
		}
		o.PayURL = result.PayURL
	case payment.TypeAlipay:
		u, err := url.Parse(result.PayURL)
		if err != nil || u.Scheme != "https" || u.Host != "openapi.alipay.com" || u.User != nil {
			return nil, ErrSubsitePaymentUnavailable
		}
		o.PayURL = result.PayURL
	case payment.TypeWxpay:
		if !strings.HasPrefix(result.QRCode, "weixin://wxpay/") {
			return nil, ErrSubsitePaymentUnavailable
		}
		o.QRCode = result.QRCode
	default:
		return nil, ErrSubsitePaymentUnavailable
	}
	if err = repo.SetPaymentCheckout(ctx, o.ID, o.PayURL, o.QRCode); err != nil {
		return nil, err
	}
	return checkoutView(o), nil
}

func (s *SubsiteService) CustomerPayment(ctx context.Context, user *StorefrontUser, id int64, sync bool) (*SubsitePaymentOrder, int64, error) {
	o, err := s.paymentRepo().CustomerPaymentOrder(ctx, user.SiteID, user.ID, id)
	if err != nil {
		return nil, 0, err
	}
	var affected int64
	if sync && o.Status == "pending" {
		affected, err = s.syncPayment(ctx, o)
		if err != nil {
			return nil, 0, err
		}
	}
	return checkoutView(o), affected, nil
}

func (s *SubsiteService) SyncOwnerPayment(ctx context.Context, ownerID, id int64) (*SubsiteOrder, int64, error) {
	o, err := s.paymentRepo().OwnerPaymentOrder(ctx, ownerID, id)
	if err != nil {
		return nil, 0, err
	}
	var affected int64
	if o.Status == "pending" {
		affected, err = s.syncPayment(ctx, o)
		if err != nil {
			return nil, 0, err
		}
	}
	return &o.SubsiteOrder, affected, nil
}
