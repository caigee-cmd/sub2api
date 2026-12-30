package handler

import (
	"context"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type SubsiteHandler struct {
	sites *service.SubsiteService
	keys  *service.APIKeyService
}

// Leave room for the base64 encoding of a 300 KiB logo and the other fields.
const maxSubsiteBrandBody = 512 << 10

func NewSubsiteHandler(sites *service.SubsiteService, keys *service.APIKeyService) *SubsiteHandler {
	return &SubsiteHandler{sites: sites, keys: keys}
}

func subsiteUserID(c *gin.Context) (int64, bool) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return 0, false
	}
	return subject.UserID, true
}

func subsitePathID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return 0, false
	}
	return id, true
}

func (h *SubsiteHandler) Me(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	site, err := h.sites.ByUser(c.Request.Context(), userID)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"site": site})
	}
}

func (h *SubsiteHandler) Apply(c *gin.Context) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	var in service.SubsiteApplication
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSubsiteBrandBody)
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	site, err := h.sites.Apply(c.Request.Context(), userID, in)
	if !response.ErrorFrom(c, err) {
		response.Success(c, site)
	}
}

func (h *SubsiteHandler) UpdateSettings(c *gin.Context) {
	h.saveSubsiteSettings(c, h.sites.UpdateSettings)
}

func (h *SubsiteHandler) UpdateBrand(c *gin.Context) {
	h.saveSubsiteSettings(c, h.sites.UpdateBrand)
}

func (h *SubsiteHandler) UpdatePricing(c *gin.Context) {
	h.saveSubsiteSettings(c, h.sites.UpdatePricing)
}

func (h *SubsiteHandler) saveSubsiteSettings(c *gin.Context, update func(context.Context, int64, service.SubsiteSettings) (*service.Subsite, error)) {
	userID, ok := subsiteUserID(c)
	if !ok {
		return
	}
	var in service.SubsiteSettings
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	site, err := update(c.Request.Context(), userID, in)
	if !response.ErrorFrom(c, err) {
		response.Success(c, site)
	}
}

func (h *SubsiteHandler) AdminList(c *gin.Context) {
	sites, groups, err := h.sites.List(c.Request.Context())
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"sites": sites, "groups": groups})
	}
}

func (h *SubsiteHandler) AdminReview(c *gin.Context) {
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	var in service.SubsiteReview
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	site, err := h.sites.Review(c.Request.Context(), id, in)
	if !response.ErrorFrom(c, err) {
		response.Success(c, site)
	}
}

func (h *SubsiteHandler) AdminReviewPaymentMode(c *gin.Context) {
	id, ok := subsitePathID(c)
	var in service.SubsitePaymentModeReview
	if !ok || !commerceJSON(c, &in) {
		return
	}
	site, err := h.sites.ReviewPaymentMode(c.Request.Context(), id, in)
	if err == nil {
		middleware.SetAuditAction(c, "admin.subsites.payment_mode."+in.Decision+"."+in.PaymentMode)
	}
	commerceResponse(c, site, err)
}
