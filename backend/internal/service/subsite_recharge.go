package service

import (
	"encoding/json"
	"math"

	"github.com/shopspring/decimal"
)

// The main balance multiplier quotes USD credited per CNY. An order freezes
// both amounts. Neither a customer nor a dealer supplies the resulting credit.
type SubsiteRechargeTerms struct {
	RechargeRate json.Number `json:"recharge_rate"`
	MinCNY       float64     `json:"min_cny"`
	MaxCNY       float64     `json:"max_cny"`
}

type SubsiteRecharge struct {
	PriceCNY  json.Number
	CreditUSD json.Number
}

func (amount SubsiteRecharge) Matches(price json.Number) bool {
	a, err := decimal.NewFromString(amount.PriceCNY.String())
	b, otherErr := decimal.NewFromString(price.String())
	return err == nil && otherErr == nil && a.Equal(b)
}

func rechargeTerms(cfg *PaymentConfig) SubsiteRechargeTerms {
	off := SubsiteRechargeTerms{RechargeRate: "0"}
	if cfg == nil || math.IsNaN(cfg.MinAmount) || math.IsInf(cfg.MinAmount, 0) || math.IsNaN(cfg.MaxAmount) || math.IsInf(cfg.MaxAmount, 0) {
		return off
	}
	rate := decimal.NewFromFloat(normalizeBalanceRechargeMultiplier(cfg.BalanceRechargeMultiplier)).Truncate(8)
	if !rate.IsPositive() || rate.GreaterThan(decimal.NewFromInt(100000000)) {
		return off
	}
	return SubsiteRechargeTerms{RechargeRate: json.Number(rate.String()), MinCNY: math.Max(0, cfg.MinAmount), MaxCNY: math.Max(0, cfg.MaxAmount)}
}

func (terms SubsiteRechargeTerms) quote(price, expectedRate json.Number) (SubsiteRecharge, error) {
	var empty SubsiteRecharge
	if !validSubsiteMoney(price, false) {
		return empty, ErrSubsiteInvalid
	}
	rate, err := decimal.NewFromString(terms.RechargeRate.String())
	if err != nil || !rate.IsPositive() {
		return empty, ErrSubsiteRechargeUnavailable
	}
	// This is only a stale-page guard. Always calculate from the server rate.
	seen, err := expectedRate.Float64()
	if err != nil || seen != rate.InexactFloat64() {
		return empty, ErrSubsiteRechargeRateChanged
	}
	paid, err := decimal.NewFromString(price.String())
	if err != nil || paid.LessThan(decimal.NewFromFloat(terms.MinCNY)) || (terms.MaxCNY > 0 && paid.GreaterThan(decimal.NewFromFloat(terms.MaxCNY))) {
		return empty, ErrSubsiteRechargeUnavailable
	}
	credit := paid.Mul(rate).Truncate(2)
	if !credit.IsPositive() || credit.GreaterThan(decimal.NewFromInt(1000000)) {
		return empty, ErrSubsiteRechargeUnavailable
	}
	return SubsiteRecharge{PriceCNY: json.Number(paid.StringFixed(2)), CreditUSD: json.Number(credit.StringFixed(2))}, nil
}

// Freeze the inverse at the ledger's precision without ever rounding a
// wholesale cost above the cash that backs the corresponding balance.
func platformRate(cfg *PaymentConfig) json.Number {
	rate, err := decimal.NewFromString(rechargeTerms(cfg).RechargeRate.String())
	if err != nil || !rate.IsPositive() {
		return "0"
	}
	cost, _ := decimal.NewFromInt(1).QuoRem(rate, 8)
	return json.Number(cost.String())
}
