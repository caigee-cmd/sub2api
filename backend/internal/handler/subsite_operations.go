package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SubsiteHandler) AdminOperations(c *gin.Context) {
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	out, err := h.sites.Operations(c.Request.Context(), id)
	commerceResponse(c, out, err)
}

func (h *SubsiteHandler) AdminUpdateOperations(c *gin.Context) {
	id, ok := subsitePathID(c)
	if !ok {
		return
	}
	adminID, ok := subsiteUserID(c)
	// A partial PUT must never silently lift a restriction.
	var body struct {
		Revision             *int64                  `json:"revision" binding:"required"`
		Paused               *bool                   `json:"paused" binding:"required"`
		RegistrationDisabled *bool                   `json:"registration_disabled" binding:"required"`
		RechargeDisabled     *bool                   `json:"recharge_disabled" binding:"required"`
		APIDisabled          *bool                   `json:"api_disabled" binding:"required"`
		IndependentAllowed   *bool                   `json:"independent_allowed" binding:"required"`
		DailyLimitUSD        *float64                `json:"daily_limit_usd" binding:"required"`
		LowSupplyUSD         *float64                `json:"low_supply_usd" binding:"required"`
		Reason               string                  `json:"reason"`
		Rates                []service.SubsiteSupply `json:"rates"`
	}
	if !ok || !commerceJSON(c, &body) {
		return
	}
	out, err := h.sites.UpdateOperations(c.Request.Context(), id, adminID, service.SubsiteOperationUpdate{
		SubsiteControls: service.SubsiteControls{
			Revision: *body.Revision, Paused: *body.Paused, RegistrationDisabled: *body.RegistrationDisabled,
			RechargeDisabled: *body.RechargeDisabled, APIDisabled: *body.APIDisabled, IndependentAllowed: *body.IndependentAllowed,
			DailyLimitUSD: *body.DailyLimitUSD, LowSupplyUSD: *body.LowSupplyUSD,
		},
		Reason: body.Reason, Rates: body.Rates,
	})
	if err == nil {
		middleware.SetAuditAction(c, "admin.subsites.operations.update")
	}
	commerceResponse(c, out, err)
}
