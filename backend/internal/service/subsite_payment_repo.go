package service

import (
	"context"
	"encoding/json"
	"time"
)

// Credentials are write-only for the merchant; never embed the ciphertext in an API response.
type SubsitePaymentChannel struct {
	CustomerDailyLimit float64     `json:"-"`
	InstanceDailyLimit float64     `json:"-"`
	MaxPendingOrders   int         `json:"-"`
	PaymentMode        string      `json:"-"`
	PlatformRate       json.Number `json:"-"`
	PlatformInstanceID string      `json:"-"`
	ID                 int64       `json:"id"`
	SiteID             int64       `json:"-"`
	Provider           string      `json:"provider"`
	MerchantHint       string      `json:"-"`
	EncryptedConfig    string      `json:"-"`
	Enabled            bool        `json:"enabled"`
	CreatedAt          time.Time   `json:"created_at"`
}

// Checkout and callback processing always use the channel version pinned to this order.
type SubsitePaymentOrder struct {
	SubsiteOrder
	CheckoutOrigin string                `json:"checkout_origin,omitempty"`
	SiteID         int64                 `json:"-"`
	Channel        SubsitePaymentChannel `json:"-"`
	PayURL         string                `json:"pay_url,omitempty"`
	QRCode         string                `json:"qr_code,omitempty"`
	Created        bool                  `json:"-"`
}

type SubsitePaymentRepository interface {
	PaymentMode(ctx context.Context, siteID int64) (string, error)
	OwnerPaymentMode(ctx context.Context, ownerID int64) (mode, pending string, independentAllowed bool, err error)
	SetPaymentMode(ctx context.Context, ownerID int64, mode string) error
	PaymentByRequest(ctx context.Context, siteID, customerID int64, requestID string) (*SubsitePaymentOrder, error)
	PaymentChannels(ctx context.Context, ownerID int64) ([]SubsitePaymentChannel, error)
	SavePaymentChannel(ctx context.Context, ownerID int64, ch SubsitePaymentChannel) error
	SetPaymentChannelEnabled(ctx context.Context, ownerID int64, provider string, enabled bool) error
	PaymentMethods(ctx context.Context, siteID int64) ([]string, error)
	CreatePaymentOrder(ctx context.Context, siteID, customerID int64, amount SubsiteRecharge, provider, requestID, reference string, expiresAt time.Time, platform *SubsitePaymentChannel) (*SubsitePaymentOrder, error)
	SetPaymentCheckout(ctx context.Context, orderID int64, payURL, qrCode string) error
	OwnerPaymentOrder(ctx context.Context, ownerID, orderID int64) (*SubsitePaymentOrder, error)
	CustomerPaymentOrder(ctx context.Context, siteID, customerID, orderID int64) (*SubsitePaymentOrder, error)
	PaymentOrderByReference(ctx context.Context, reference string) (*SubsitePaymentOrder, error)
	SettlePaymentOrder(ctx context.Context, channelID int64, reference, tradeNo string, amountCents int64) (int64, error)
	ClosePaymentOrder(ctx context.Context, channelID int64, reference, reason string) error
}
