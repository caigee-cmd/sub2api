package handler

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SubsiteHandler) ownerSettlements(c *gin.Context) {
	uid, ok := subsiteUserID(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	out, err := h.sites.OwnerSettlements(c.Request.Context(), uid, page)
	commerceResponse(c, out, err)
}

func (h *SubsiteHandler) requestPayout(c *gin.Context) {
	uid, ok := subsiteUserID(c)
	var in service.SubsitePayoutRequest
	if !ok || !commerceJSON(c, &in) {
		return
	}
	err := h.sites.RequestPayout(c.Request.Context(), uid, in)
	commerceResponse(c, gin.H{"ok": true}, err)
}

func (h *SubsiteHandler) AdminSettlements(c *gin.Context) {
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	out, err := h.sites.AdminSettlements(c.Request.Context(), id, page)
	commerceResponse(c, out, err)
}

func (h *SubsiteHandler) AdminOrders(c *gin.Context) {
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	out, err := h.sites.AdminOrders(c.Request.Context(), id, page, c.DefaultQuery("filter", "all"), c.Query("search"))
	commerceResponse(c, out, err)
}

func subsiteFinanceIDs(c *gin.Context, field string) (adminID, siteID, itemID int64, ok bool) {
	adminID, ok = subsiteUserID(c)
	if !ok {
		return
	}
	siteID, ok = subsitePathID(c)
	if !ok {
		return
	}
	itemID, err := strconv.ParseInt(c.Param(field), 10, 64)
	if err != nil || itemID <= 0 {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		ok = false
	}
	return
}

func (h *SubsiteHandler) ReviewPayout(c *gin.Context) {
	adminID, siteID, id, ok := subsiteFinanceIDs(c, "payout_id")
	var in service.SubsitePayoutReview
	if !ok || !commerceJSON(c, &in) {
		return
	}
	err := h.sites.ReviewPayout(c.Request.Context(), adminID, siteID, id, in)
	if err == nil {
		middleware.SetAuditAction(c, "admin.subsites.payout."+in.Decision)
	}
	commerceResponse(c, gin.H{"ok": true}, err)
}

func (h *SubsiteHandler) SyncAdminPayment(c *gin.Context) {
	_, siteID, id, ok := subsiteFinanceIDs(c, "order_id")
	if !ok {
		return
	}
	order, affected, err := h.sites.SyncAdminPayment(c.Request.Context(), siteID, id)
	h.balanceResponse(c, affected, order, err)
}

func (h *SubsiteHandler) ReverseOrder(c *gin.Context) {
	adminID, siteID, id, ok := subsiteFinanceIDs(c, "order_id")
	var in service.SubsiteReversal
	if !ok || !commerceJSON(c, &in) {
		return
	}
	affected, err := h.sites.ReverseOrder(c.Request.Context(), adminID, siteID, id, in)
	if err == nil {
		middleware.SetAuditAction(c, "admin.subsites.orders."+in.Kind)
	}
	h.balanceResponse(c, affected, gin.H{"ok": true}, err)
}
