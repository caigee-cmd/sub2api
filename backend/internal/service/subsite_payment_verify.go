package service

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
)

func (g *subsiteGateway) matchesMerchant(meta map[string]string) bool {
	switch g.ProviderKey() {
	case payment.TypeEasyPay:
		return g.pid != "" && meta["pid"] == g.pid && (meta["query_pid"] == "" || meta["query_pid"] == g.pid)
	case payment.TypeAlipay:
		return g.AppID != "" && meta["app_id"] == g.AppID
	case payment.TypeWxpay:
		return g.AppID != "" && g.MchID != "" && meta["appid"] == g.AppID && meta["mchid"] == g.MchID && meta["currency"] == "CNY"
	}
	return false
}

// A verified notification selects the original merchant and transaction. A
// separate query against the official gateway is the sole source of credit.
func (s *SubsiteService) NotifyPayment(ctx context.Context, method, reference, raw string, headers map[string]string, isGET bool) (int64, string, error) {
	if !subsitePaymentMethod(method) || !subsitePaymentReference.MatchString(reference) {
		return 0, "", ErrSubsitePaymentVerify
	}
	o, err := s.paymentRepo().PaymentOrderByReference(ctx, reference)
	if err != nil {
		return 0, "", err
	}
	if o.Provider != method || o.Reference != reference {
		return 0, "", ErrSubsitePaymentVerify
	}
	g, err := s.orderGateway(o)
	if err != nil {
		return 0, "", err
	}
	if isGET && g.ProviderKey() != payment.TypeEasyPay {
		return 0, "", ErrSubsitePaymentVerify
	}
	affected, err := s.verifyNotification(ctx, o, g, raw, headers)
	return affected, g.ProviderKey(), err
}

func (s *SubsiteService) verifyNotification(ctx context.Context, o *SubsitePaymentOrder, g *subsiteGateway, raw string, headers map[string]string) (int64, error) {
	reference := o.Reference
	verifyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	note, err := g.VerifyNotification(verifyCtx, raw, headers)
	if err != nil {
		return 0, ErrSubsitePaymentVerify
	}
	if note == nil || note.Status != payment.ProviderStatusSuccess {
		return 0, nil
	}
	expected, err := payment.YuanToFen(o.PriceCNY.String())
	if err != nil || expected <= 0 || note.OrderID != reference || note.TradeNo == "" || note.Amount != payment.FenToYuan(expected) || !g.matchesMerchant(note.Metadata) {
		return 0, ErrSubsitePaymentVerify
	}
	if g.ProviderKey() == payment.TypeEasyPay {
		form, err := url.ParseQuery(raw)
		if err != nil || !subsiteMoney.MatchString(form.Get("money")) || form.Get("type") != "" && form.Get("type") != o.Provider {
			return 0, ErrSubsitePaymentVerify
		}
		for _, values := range form {
			if len(values) != 1 {
				return 0, ErrSubsitePaymentVerify
			}
		}
	} else if g.ProviderKey() == payment.TypeAlipay {
		// The shared adapter supports fallbacks for older platform integrations.
		// Here both app_id and the original total must be present in the signed form.
		form, err := url.ParseQuery(raw)
		if err != nil || form.Get("app_id") != g.AppID || !subsiteMoney.MatchString(form.Get("total_amount")) {
			return 0, ErrSubsitePaymentVerify
		}
		for _, values := range form {
			if len(values) != 1 {
				return 0, ErrSubsitePaymentVerify
			}
		}
		total, err := payment.YuanToFen(form.Get("total_amount"))
		if err != nil || total != expected || (form.Get("trans_currency") != "" && form.Get("trans_currency") != "CNY") {
			return 0, ErrSubsitePaymentVerify
		}
	} else if note.Metadata["trade_state"] != "SUCCESS" {
		return 0, ErrSubsitePaymentVerify
	}
	if o.Status == SubsiteApproved && o.TradeNo == note.TradeNo {
		return 0, nil
	}
	return s.confirmSubsitePayment(ctx, o, g, note.TradeNo)
}

func (s *SubsiteService) syncPayment(ctx context.Context, o *SubsitePaymentOrder) (int64, error) {
	g, err := s.orderGateway(o)
	if err != nil {
		return 0, err
	}
	return s.confirmSubsitePayment(ctx, o, g, "")
}

func (s *SubsiteService) confirmSubsitePayment(ctx context.Context, o *SubsitePaymentOrder, g *subsiteGateway, notifiedTrade string) (int64, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	q, err := g.QueryOrder(queryCtx, o.Reference)
	if err != nil || q == nil {
		return 0, ErrSubsitePaymentVerify
	}
	if q.Status == payment.ProviderStatusPending && notifiedTrade == "" {
		return 0, nil
	}
	// A few EasyPay gateways omit the merchant order ID. Only accept that
	// response paired with a verified notification and matching trade number.
	missingEcho := g.ProviderKey() == payment.TypeEasyPay && q.OrderID == "" && notifiedTrade != "" && q.TradeNo == notifiedTrade
	if (!missingEcho && q.OrderID != o.Reference) || !g.matchesMerchant(q.Metadata) {
		return 0, ErrSubsitePaymentVerify
	}
	if g.ProviderKey() == payment.TypeEasyPay && q.Metadata["query_type"] != "" && q.Metadata["query_type"] != o.Provider {
		return 0, ErrSubsitePaymentVerify
	}
	if q.Status == payment.ProviderStatusFailed && notifiedTrade == "" {
		const reason = "Payment closed"
		if err = s.paymentRepo().ClosePaymentOrder(ctx, o.Channel.ID, o.Reference, reason); err != nil {
			return 0, err
		}
		o.Status, o.Reason = SubsiteRejected, reason
		return 0, nil
	}
	if q.Status != payment.ProviderStatusPaid || strings.TrimSpace(q.TradeNo) == "" || q.TradeNo == o.Reference || (notifiedTrade != "" && q.TradeNo != notifiedTrade) {
		return 0, ErrSubsitePaymentVerify
	}
	// Domestic Alipay may omit trans_currency. WeChat always returns currency.
	if q.Currency != "CNY" && !(g.ProviderKey() == payment.TypeAlipay && q.Currency == "") {
		return 0, ErrSubsitePaymentVerify
	}
	expected, err := payment.YuanToFen(o.PriceCNY.String())
	if err != nil || expected <= 0 || q.TotalFen != expected {
		return 0, ErrSubsitePaymentVerify
	}
	affected, err := s.paymentRepo().SettlePaymentOrder(ctx, o.Channel.ID, o.Reference, q.TradeNo, expected)
	if err != nil {
		return 0, err
	}
	o.Status, o.TradeNo = SubsiteApproved, q.TradeNo
	return affected, nil
}
