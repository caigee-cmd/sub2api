package service

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/shopspring/decimal"
)

// SubsiteSale records the other side of a customer's BalanceCost. Rates were
// obtained when the request was admitted, not when the usage worker ran.
type SubsiteSale struct {
	SiteID, CustomerID, GroupID int64
	BaseCost, SupplyCost        float64
}

var ErrSubsiteBilling = errors.New("invalid or unavailable storefront billing")

func priceSubsiteUsage(p *postUsageBillingParams, log *UsageLog) (*SubsiteSale, error) {
	if p.APIKey == nil || p.APIKey.Subsite == nil {
		return nil, nil
	}
	site := p.APIKey.Subsite
	if p.SimpleModeKeyRateLimitOnly || p.IsSubscriptionBill || p.Subscription != nil || p.Cost == nil ||
		p.User == nil || p.User.ID != p.APIKey.UserID || site.SiteID <= 0 || site.CustomerID <= 0 || site.GroupID <= 0 ||
		!(site.Retail >= site.Supply && site.Supply > 0 && site.Retail <= 100) ||
		!(p.Cost.TotalCost >= 0) || math.IsInf(p.Cost.TotalCost, 0) {
		return nil, ErrSubsiteBilling
	}
	// TotalCost is the upstream model price before account/group multipliers.
	// Apply each absolute rate exactly once, at the same precision as the user's
	// wallet. This keeps the customer's ledger and key counters in agreement.
	base := decimal.NewFromFloat(p.Cost.TotalCost).Round(10)
	charge := func(rate float64) float64 {
		return base.Mul(decimal.NewFromFloat(rate)).Round(UsageBillingMonetaryScale).InexactFloat64()
	}
	p.Cost.ActualCost = charge(site.Retail)
	if log != nil {
		log.ActualCost = p.Cost.ActualCost
		log.RateMultiplier = site.Retail
	}
	return &SubsiteSale{SiteID: site.SiteID, CustomerID: site.CustomerID, GroupID: site.GroupID,
		BaseCost: base.InexactFloat64(), SupplyCost: charge(site.Supply)}, nil
}

// ReserveGatewayInflight also protects the storefront's shared supply wallet
// across simultaneous users. Both reservations follow the existing request
// lifetime, including the handoff to the asynchronous billing worker.
func (s *BillingCacheService) ReserveGatewayInflight(ctx context.Context, key *APIKey, sub *UserSubscription, estimate float64) (*InflightReservation, error) {
	site := key.Subsite
	// Reserve the entire estimate for platform-funded customers: a platform
	// receipt substitutes for prepaid supply only up to its remaining value.
	res, err := s.reserveInflight(ctx, key.User, key.Group, sub, estimate, true, site == nil || site.PlatformBalance <= 0)
	if site == nil || err != nil || !s.InflightReservationEnabled() || estimate <= 0 {
		return res, err
	}
	if res == nil {
		return nil, ErrBillingServiceUnavailable
	}
	scope := "subsite:" + strconv.FormatInt(site.SiteID, 10)
	uncovered := res.Amount()
	if site.PlatformBalance > 0 {
		// Compare at wallet precision so decimal balances that exactly cover a
		// request don't leave a tiny artificial shortfall in the supply wallet.
		if QuantizeUsageBillingAmount(res.priorBalanceHolds+res.Amount()) > site.CustomerBalance {
			res.Release()
			return nil, ErrInsufficientBalance
		}
		uncovered = QuantizeUsageBillingAmount(uncovered - math.Max(0, site.PlatformBalance-res.priorBalanceHolds))
		if uncovered <= 0 {
			return res, nil
		}
	}
	amount := uncovered * site.Supply / site.Retail
	res, pending := s.reserveInflightScope(ctx, res, key.User.ID, scope, amount)
	if res.scopeCache == nil {
		res.Release()
		return nil, ErrBillingServiceUnavailable
	}
	// Mirror the normal wallet policy: a single request is allowed while the
	// balance is positive, but concurrent estimates must fit the remainder.
	if site.SupplyBalance <= 0 || ((site.PlatformBalance > 0 || pending > 0) && QuantizeUsageBillingAmount(pending+amount) > site.SupplyBalance) {
		res.Release()
		return nil, ErrInsufficientBalance
	}
	return res, nil
}
