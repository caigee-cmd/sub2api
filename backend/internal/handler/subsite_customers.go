package handler

import (
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SubsiteHandler) IssueInvite(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	var in struct {
		Label string `json:"label"`
	}
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	token, expires, err := h.sites.IssueInvite(c.Request.Context(), userID, in.Label)
	if !response.ErrorFrom(c, err) {
		c.Header("Cache-Control", "no-store")
		response.Success(c, gin.H{"token": token, "expires_at": expires})
	}
}

func (h *SubsiteHandler) PreviewInvite(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	name, slug, err := h.sites.PreviewInvite(c.Request.Context(), userID, in.Token)
	if !response.ErrorFrom(c, err) {
		c.Header("Cache-Control", "no-store")
		response.Success(c, gin.H{"site_name": name, "slug": slug})
	}
}

func (h *SubsiteHandler) Join(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	id, name, err := h.sites.Join(c.Request.Context(), userID, in.Token)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"id": id, "site_name": name})
	}
}

func (h *SubsiteHandler) Memberships(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	items, err := h.sites.Memberships(ctx, userID)
	if response.ErrorFrom(c, err) {
		return
	}
	// Only advertise groups that both the site and the customer's account can use.
	if slices.ContainsFunc(items, func(m service.SubsiteMembership) bool { return len(m.Groups) > 0 }) {
		groups, err := h.keys.GetAvailableGroups(ctx, userID)
		if response.ErrorFrom(c, err) {
			return
		}
		allowed := make(map[int64]bool, len(groups))
		for _, g := range groups {
			allowed[g.ID] = true
		}
		for i := range items {
			items[i].Groups = slices.DeleteFunc(items[i].Groups, func(g service.SubsiteGroup) bool { return !allowed[g.ID] })
		}
	}
	response.Success(c, gin.H{"items": items})
}

func (h *SubsiteHandler) CreateMemberKey(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	var in struct {
		GroupID int64 `json:"group_id"`
	}
	if c.ShouldBindJSON(&in) != nil || in.GroupID <= 0 {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	key, err := h.keys.CreateSubsiteKey(c.Request.Context(), userID, id, in.GroupID)
	if !response.ErrorFrom(c, err) {
		c.Header("Cache-Control", "no-store")
		response.Success(c, gin.H{"id": key.ID, "name": key.Name, "key": key.Key})
	}
}

func (h *SubsiteHandler) SetCustomerLabel(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	var in struct {
		Label string `json:"label"`
	}
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	label, err := h.sites.SetCustomerLabel(c.Request.Context(), userID, id, in.Label)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"id": id, "label": label})
	}
}

func (h *SubsiteHandler) SetCustomerStatus(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	err := h.sites.SetCustomerStatus(c.Request.Context(), userID, id, in.Status)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"id": id, "status": in.Status})
	}
}

func subsiteReportParams(c *gin.Context) (int64, service.SubsiteReportQuery, bool) {
	var q service.SubsiteReportQuery
	userID, ok := subsiteUserID(c)
	if !ok {
		return 0, q, false
	}
	if c.ShouldBindQuery(&q) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return 0, q, false
	}
	return userID, q, true
}

func (h *SubsiteHandler) Customers(c *gin.Context) {
	userID, q, ok := subsiteReportParams(c)
	if !ok {
		return
	}
	page, err := h.sites.Customers(c.Request.Context(), userID, q)
	if !response.ErrorFrom(c, err) {
		response.Success(c, page)
	}
}

func (h *SubsiteHandler) OwnerUsage(c *gin.Context) {
	userID, q, ok := subsiteReportParams(c)
	if !ok {
		return
	}
	page, err := h.sites.OwnerUsage(c.Request.Context(), userID, q)
	if !response.ErrorFrom(c, err) {
		response.Success(c, page)
	}
}

func (h *SubsiteHandler) MemberUsage(c *gin.Context) {
	userID, q, ok := subsiteReportParams(c)
	if !ok {
		return
	}
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	page, err := h.sites.MemberUsage(c.Request.Context(), userID, id, q)
	if !response.ErrorFrom(c, err) {
		response.Success(c, page)
	}
}
