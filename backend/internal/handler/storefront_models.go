package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// A storefront never returns the upstream plaza DTO, group metadata or supply prices.
type storeModel struct {
	GroupID  int64    `json:"group_id"`
	Name     string   `json:"name"`
	Platform string   `json:"platform"`
	Input    *float64 `json:"input_per_million"`
	Output   *float64 `json:"output_per_million"`
	Request  *float64 `json:"per_request"`
}

func storeModels(rates []service.StorefrontRate, groups []service.PlazaGroup) []storeModel {
	allowed := make(map[int64]float64, len(rates))
	for _, r := range rates {
		allowed[r.GroupID] = r.Retail
	}
	items := make([]storeModel, 0)
	for _, g := range groups {
		retail, ok := allowed[g.ID]
		if !ok || g.SubscriptionType != "standard" {
			continue
		}
		price := func(p *float64, scale float64) *float64 {
			if p == nil {
				return nil
			}
			v := *p * scale * retail
			return &v
		}
		for _, m := range g.Models {
			row := storeModel{GroupID: g.ID, Name: m.Name, Platform: m.Platform}
			if p := m.Pricing; p != nil {
				switch p.BillingMode {
				case service.BillingModeVideo:
					continue
				case service.BillingModeToken:
					row.Input = price(p.InputPrice, 1e6)
					row.Output = price(p.OutputPrice, 1e6)
				case service.BillingModePerRequest:
					row.Request = price(p.PerRequestPrice, 1)
				}
			}
			items = append(items, row)
		}
	}
	return items
}

func (h *SubsiteHandler) StoreModels(plaza *ModelPlazaHandler) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		if plaza == nil || plaza.settingService == nil || plaza.plazaService == nil {
			response.NotFound(c, "Catalog unavailable")
			return
		}
		rt := plaza.settingService.GetModelPlazaRuntime(ctx)
		if !rt.Enabled {
			response.NotFound(c, "Catalog unavailable")
			return
		}
		site := currentStore(c)
		if rt.RequireAuth {
			_, err := h.sites.StoreSession(ctx, site.ID, c.Request.Host, storeCookie(c))
			if response.ErrorFrom(c, err) {
				return
			}
		}
		groups, err := plaza.plazaService.ListGroups(ctx)
		if response.ErrorFrom(c, err) {
			return
		}
		response.Success(c, storeModels(site.Rates, groups))
	}
}
