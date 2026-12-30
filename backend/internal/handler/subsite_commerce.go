package handler

import (
	"encoding/json"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Both groups must already have their respective authentication middleware.
func (h *SubsiteHandler) RegisterCommerceRoutes(owner, customer *gin.RouterGroup) {
	owner.GET("/commerce", h.commerce)
	owner.GET("/settlements", h.ownerSettlements)
	owner.POST("/settlements", h.requestPayout)
	owner.POST("/orders/:id/review", h.reviewOrder)
	owner.POST("/codes", h.issueCode)
	owner.POST("/customers/:id/adjust", h.adjustBalance)
	owner.POST("/fund", h.fundSupply)
	customer.GET("/wallet", h.storeWallet)
	customer.POST("/orders", h.submitOrder)
	customer.POST("/redeem", h.redeemCode)
}

func commerceJSON(c *gin.Context, dst any) bool {
	if c.ShouldBindJSON(dst) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return false
	}
	return true
}

func commerceResponse(c *gin.Context, data any, err error) {
	c.Header("Cache-Control", "no-store")
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) balanceResponse(c *gin.Context, userID int64, data any, err error) {
	if err == nil {
		h.keys.InvalidateSubsiteBalance(c.Request.Context(), userID)
	}
	commerceResponse(c, data, err)
}

func (h *SubsiteHandler) commerce(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	out, err := h.sites.Commerce(c.Request.Context(), userID, page)
	commerceResponse(c, out, err)
}

func (h *SubsiteHandler) reviewOrder(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	var in struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if !ok || !commerceJSON(c, &in) {
		return
	}
	affected, err := h.sites.ReviewOrder(c.Request.Context(), userID, id, in.Decision, in.Reason)
	h.balanceResponse(c, affected, gin.H{"ok": true}, err)
}

func (h *SubsiteHandler) issueCode(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	var in struct {
		Amount json.Number `json:"amount"`
	}
	if !ok || !commerceJSON(c, &in) {
		return
	}
	code, err := h.sites.IssueCode(c.Request.Context(), userID, in.Amount)
	commerceResponse(c, gin.H{"code": code}, err)
}

func (h *SubsiteHandler) adjustBalance(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	var in service.SubsiteTransfer
	if !ok || !commerceJSON(c, &in) {
		return
	}
	affected, err := h.sites.AdjustBalance(c.Request.Context(), userID, id, in)
	h.balanceResponse(c, affected, gin.H{"ok": true}, err)
}

func (h *SubsiteHandler) fundSupply(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	var in service.SubsiteTransfer
	if !ok || !commerceJSON(c, &in) {
		return
	}
	affected, err := h.sites.FundSupply(c.Request.Context(), userID, in)
	h.balanceResponse(c, affected, gin.H{"ok": true}, err)
}

func (h *SubsiteHandler) storeWallet(c *gin.Context) {
	user, ok := storefrontUser(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	out, err := h.sites.Wallet(c.Request.Context(), user.SiteID, user.ID, page)
	commerceResponse(c, out, err)
}

func (h *SubsiteHandler) submitOrder(c *gin.Context) {
	user, ok := storefrontUser(c)
	var in struct {
		AmountCNY    json.Number `json:"amount_cny"`
		RechargeRate json.Number `json:"recharge_rate"`
		Reference    string      `json:"reference"`
	}
	if !ok || !commerceJSON(c, &in) {
		return
	}
	order, err := h.sites.SubmitOrder(c.Request.Context(), user.SiteID, user.ID, in.AmountCNY, in.RechargeRate, in.Reference)
	commerceResponse(c, order, err)
}

func (h *SubsiteHandler) redeemCode(c *gin.Context) {
	user, ok := storefrontUser(c)
	var in struct {
		Code string `json:"code"`
	}
	if !ok || !commerceJSON(c, &in) {
		return
	}
	amount, err := h.sites.RedeemCode(c.Request.Context(), user.SiteID, user.ID, in.Code)
	h.balanceResponse(c, user.UserID, gin.H{"amount": amount}, err)
}
