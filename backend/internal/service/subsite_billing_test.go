package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSubsiteUsagePricesAreAbsolute(t *testing.T) {
	p := &postUsageBillingParams{
		User: &User{ID: 31}, Account: &Account{ID: 1}, APIKey: &APIKey{ID: 22, UserID: 31},
		Cost: &CostBreakdown{TotalCost: 10, ActualCost: 33},
	}
	log := &UsageLog{ActualCost: 33, RateMultiplier: 3.3}
	legacy := buildUsageBillingCommand("legacy", log, p)
	require.Nil(t, legacy.SubsiteSale)
	require.Equal(t, float64(33), legacy.BalanceCost)
	p.APIKey.Subsite = &SubsiteKeyBilling{SiteID: 9, GroupID: 5, CustomerID: 7, Retail: 1.5, Supply: 0.8}
	cmd := buildUsageBillingCommand("site", log, p)
	require.NotNil(t, cmd)
	require.Equal(t, float64(15), cmd.BalanceCost)
	require.Equal(t, cmd.BalanceCost, log.ActualCost)
	require.Equal(t, cmd.BalanceCost, p.Cost.ActualCost)
	require.Equal(t, 1.5, log.RateMultiplier)
	require.Equal(t, &SubsiteSale{SiteID: 9, GroupID: 5, CustomerID: 7, BaseCost: 10, SupplyCost: 8}, cmd.SubsiteSale)
	p.Cost.TotalCost = 0.00000001
	cmd = buildUsageBillingCommand("fractional", log, p)
	require.Equal(t, 0.00000002, cmd.BalanceCost)
	require.Equal(t, 0.00000001, cmd.SubsiteSale.SupplyCost)
	// Missing durable billing cannot silently take the single-wallet fallback.
	applied, err := applyUsageBilling(context.Background(), "offline", log, p, &billingDeps{}, nil)
	require.False(t, applied)
	require.ErrorIs(t, err, ErrSubsiteBilling)
	p.APIKey.Subsite.Retail = 0.1
	require.Nil(t, buildUsageBillingCommand("undersold", log, p))
}

type subsiteReservationCache struct {
	BillingCache
	holds     map[string]map[string]float64
	userHolds map[string]bool
	prior     float64
}

func (c *subsiteReservationCache) GetUserBalance(context.Context, int64) (float64, error) {
	return 100, nil
}
func (c *subsiteReservationCache) ReserveInflightBalance(_ context.Context, _ int64, id string, _, _ float64, _ time.Duration) (bool, float64, error) {
	c.userHolds[id] = true
	return true, c.prior, nil
}
func (c *subsiteReservationCache) ReleaseInflightBalance(_ context.Context, _ int64, id string) error {
	delete(c.userHolds, id)
	return nil
}
func (c *subsiteReservationCache) ReserveInflightScope(_ context.Context, scope, id string, amount float64, _ time.Duration) (float64, error) {
	if c.holds[scope] == nil {
		c.holds[scope] = map[string]float64{}
	}
	var previous float64
	for _, v := range c.holds[scope] {
		previous += v
	}
	c.holds[scope][id] = amount
	return previous, nil
}
func (c *subsiteReservationCache) ReleaseInflightScope(_ context.Context, scope, id string) error {
	delete(c.holds[scope], id)
	return nil
}

func TestSubsiteSupplyReservation(t *testing.T) {
	cache := &subsiteReservationCache{holds: map[string]map[string]float64{}, userHolds: map[string]bool{}}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	s := &BillingCacheService{cache: cache, cfg: cfg}
	request := func(uid, siteID int64) (*InflightReservation, error) {
		key := &APIKey{User: &User{ID: uid}, UserID: uid}
		if siteID != 0 {
			key.Subsite = &SubsiteKeyBilling{SiteID: siteID, Retail: 1.5, Supply: 0.8, SupplyBalance: 12}
		}
		return s.ReserveGatewayInflight(context.Background(), key, nil, 15)
	}
	first, err := request(1, 1)
	require.NoError(t, err)
	require.Contains(t, cache.holds["subsite:1"], first.requestID)
	require.Equal(t, float64(8), cache.holds["subsite:1"][first.requestID])
	workerDone := first.Acquire()
	first.HandlerDone()
	_, err = request(2, 1)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Len(t, cache.holds["subsite:1"], 1)
	require.Len(t, cache.userHolds, 1)
	other, err := request(3, 2)
	require.NoError(t, err)
	other.HandlerDone()
	workerDone()
	second, err := request(2, 1)
	require.NoError(t, err)
	second.HandlerDone()
	main, err := request(4, 0)
	require.NoError(t, err)
	require.Empty(t, main.scopes)
	main.HandlerDone()
	require.Empty(t, cache.userHolds)
	require.Empty(t, cache.holds["subsite:1"])
}

func TestSubsitePlatformReservation(t *testing.T) {
	cache := &subsiteReservationCache{holds: map[string]map[string]float64{}, userHolds: map[string]bool{}}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	cfg.Billing.InflightReservation.MaxReservationUSD = 1
	service := &BillingCacheService{cache: cache, cfg: cfg}
	key := &APIKey{User: &User{ID: 3}, UserID: 3, Subsite: &SubsiteKeyBilling{
		SiteID: 1, CustomerID: 11, Retail: 1, Supply: 0.5, CustomerBalance: 12, PlatformBalance: 10, SupplyBalance: -1,
	}}
	ctx := context.Background()
	// No merchant pre-funding is necessary when the whole request is covered.
	hold, err := service.ReserveGatewayInflight(ctx, key, nil, 0.05)
	require.NoError(t, err)
	require.Empty(t, hold.scopes)
	hold.HandlerDone()
	// A 0.1 USD hold plus 0.2 USD can consume the exact final 0.3 USD.
	cache.prior = 0.1
	key.Subsite.PlatformBalance = 0.3
	hold, err = service.ReserveGatewayInflight(ctx, key, nil, 0.2)
	require.NoError(t, err)
	require.Empty(t, hold.scopes)
	hold.HandlerDone()
	key.Subsite.PlatformBalance = 10
	// This customer's first request is holding 8 of 10 platform USD. A second
	// one must cover its remaining 2 USD from independent funding, not reuse 8.
	cache.prior = 8
	_, err = service.ReserveGatewayInflight(ctx, key, nil, 4)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Empty(t, cache.userHolds)
	require.Empty(t, cache.holds["subsite:1"])
	key.Subsite.SupplyBalance = 2
	hold, err = service.ReserveGatewayInflight(ctx, key, nil, 4)
	require.NoError(t, err)
	require.Equal(t, 1.0, cache.holds["subsite:1"][hold.requestID])
	hold.HandlerDone()
	_, err = service.ReserveGatewayInflight(ctx, key, nil, 5)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Empty(t, cache.userHolds)
	require.Empty(t, cache.holds["subsite:1"])
}
