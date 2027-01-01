package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestStoreModelsScopedRetail(t *testing.T) {
	input := 0.000002
	models := []service.PlazaModel{{Name: "text", Pricing: &service.ChannelModelPricing{BillingMode: service.BillingModeToken, InputPrice: &input}}, {Name: "video", Pricing: &service.ChannelModelPricing{BillingMode: service.BillingModeVideo}}}
	rates := []service.StorefrontRate{{GroupID: 2, Retail: 1.5}}
	groups := []service.PlazaGroup{{ID: 1, SubscriptionType: "standard", Models: models}, {ID: 2, SubscriptionType: "standard", Models: models, RateMultiplier: 10}}
	items := storeModels(rates, groups)
	require.Len(t, items, 1)
	require.Equal(t, int64(2), items[0].GroupID)
	require.Equal(t, 3.0, *items[0].Input)
	require.Nil(t, items[0].Output)
	require.Empty(t, storeModels(nil, groups))
}
