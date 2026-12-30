package handler

import (
	"io"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SubsiteHandler) PaymentChannels(c *gin.Context) {
	uid, ok := subsiteUserID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodPut {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var input struct {
			Enabled *bool             `json:"enabled" binding:"required"`
			Config  map[string]string `json:"config"`
		}
		if !commerceJSON(c, &input) {
			return
		}
		if response.ErrorFrom(c, h.sites.SavePaymentChannel(ctx, uid, c.Param("provider"), *input.Enabled, input.Config)) {
			return
		}
	}
	settings, err := h.sites.PaymentChannels(ctx, uid)
	commerceResponse(c, settings, err)
}

func (h *SubsiteHandler) SetPaymentMode(c *gin.Context) {
	uid, ok := subsiteUserID(c)
	var in struct {
		Mode string `json:"payment_mode"`
	}
	if !ok || !commerceJSON(c, &in) {
		return
	}
	if response.ErrorFrom(c, h.sites.SetPaymentMode(c.Request.Context(), uid, in.Mode)) {
		return
	}
	settings, err := h.sites.PaymentChannels(c.Request.Context(), uid)
	commerceResponse(c, settings, err)
}

func (h *SubsiteHandler) StorePaymentChannels(c *gin.Context) {
	_, ok := storefrontUser(c)
	if !ok {
		return
	}
	if !currentStore(c).RechargeOpen {
		commerceResponse(c, gin.H{"providers": []string{}, "payment_mode": currentStore(c).PaymentMode}, nil)
		return
	}
	methods, err := h.sites.PaymentMethods(c.Request.Context(), currentStore(c))
	commerceResponse(c, gin.H{"providers": methods, "payment_mode": currentStore(c).PaymentMode}, err)
}

func (h *SubsiteHandler) Checkout(c *gin.Context) {
	u, ok := storefrontUser(c)
	var in service.SubsiteCheckout
	if !ok || !commerceJSON(c, &in) {
		return
	}
	o, err := h.sites.Checkout(c.Request.Context(), u, c.Request.Host, in)
	commerceResponse(c, o, err)
}

func (h *SubsiteHandler) StorePayment(c *gin.Context) {
	u, ok := storefrontUser(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	o, affected, err := h.sites.CustomerPayment(c.Request.Context(), u, id, c.Request.Method == http.MethodPost)
	h.balanceResponse(c, affected, o, err)
}

func (h *SubsiteHandler) SyncOwnerPayment(c *gin.Context) {
	uid, ok := subsiteUserID(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	o, affected, err := h.sites.SyncOwnerPayment(c.Request.Context(), uid, id)
	h.balanceResponse(c, affected, o, err)
}

// Webhooks use gateway acknowledgements, not the panel API envelope. Never
// echo provider errors, signed payloads or order details to this public route.
func (h *SubsiteHandler) SubsitePaymentNotify(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var raw []byte
	var err error
	get := c.Request.Method == http.MethodGet
	if get {
		raw = []byte(c.Request.URL.RawQuery)
	} else {
		raw, err = io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	}
	if err != nil || len(raw) == 0 || len(raw) > 64<<10 {
		c.Status(http.StatusBadRequest)
		return
	}
	headers := make(map[string]string)
	for _, key := range []string{"Wechatpay-Serial", "Wechatpay-Signature", "Wechatpay-Timestamp", "Wechatpay-Nonce", "Wechatpay-Signature-Type"} {
		if v := c.GetHeader(key); v != "" {
			headers[key] = v
		}
	}
	method := c.Param("provider")
	affected, provider, err := h.sites.NotifyPayment(c.Request.Context(), method, c.Param("reference"), string(raw), headers, get)
	if err != nil {
		// A valid payment may still be waiting for the query or database.
		c.String(http.StatusServiceUnavailable, "fail")
		return
	}
	h.keys.InvalidateSubsiteBalance(c.Request.Context(), affected)
	writeSuccessResponse(c, provider)
}
