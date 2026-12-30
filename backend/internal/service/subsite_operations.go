package service

import (
	"context"
	"math"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrSubsiteOperationsConflict  = infraerrors.Conflict("SUBSITE_OPERATIONS_CONFLICT", "These controls have changed. Refresh and try again")
	ErrSubsiteIndependentDisabled = infraerrors.Forbidden("SUBSITE_INDEPENDENT_DISABLED", "Independent collection has not been authorized")
)

type SubsiteControls struct {
	Revision             int64   `json:"revision"`
	Paused               bool    `json:"paused"`
	RegistrationDisabled bool    `json:"registration_disabled"`
	RechargeDisabled     bool    `json:"recharge_disabled"`
	APIDisabled          bool    `json:"api_disabled"`
	IndependentAllowed   bool    `json:"independent_allowed"`
	DailyLimitUSD        float64 `json:"daily_limit_usd"`
	LowSupplyUSD         float64 `json:"low_supply_usd"`
}

type SubsiteOperationStatus struct {
	SubsiteControls
	SupplyBalance     float64 `json:"supply_balance"`
	SupplyLow         bool    `json:"supply_low"`
	DailySpentUSD     float64 `json:"daily_spent_usd"`
	DailyLimitReached bool    `json:"daily_limit_reached"`
	RechargeOpen      bool    `json:"recharge_open"`
}

type SubsiteOperationLog struct {
	AdminID   int64     `json:"admin_id"`
	Revision  int64     `json:"revision"`
	Reason    string    `json:"reason"`
	Changes   []string  `json:"changes"`
	CreatedAt time.Time `json:"created_at"`
}

type SubsiteOperations struct {
	SubsiteOperationStatus
	Published           bool                  `json:"published"`
	RegistrationOpen    bool                  `json:"registration_open"`
	PaymentMode         string                `json:"payment_mode"`
	PendingPaymentMode  string                `json:"pending_payment_mode"`
	PaymentModeRevision int64                 `json:"payment_mode_revision"`
	Groups              []SubsiteGroup        `json:"groups"`
	CustomerCount       int64                 `json:"customer_count"`
	SalesUSD            float64               `json:"sales_usd"`
	SupplyCostUSD       float64               `json:"supply_cost_usd"`
	ProfitUSD           float64               `json:"profit_usd"`
	Rates               []SubsiteRate         `json:"rates"`
	Logs                []SubsiteOperationLog `json:"logs"`
}

type SubsiteOperationUpdate struct {
	SubsiteControls
	Reason string          `json:"reason"`
	Rates  []SubsiteSupply `json:"rates"`
}

type SubsiteOperationsRepository interface {
	Operations(context.Context, int64) (*SubsiteOperations, error)
	UpdateOperations(context.Context, int64, int64, SubsiteOperationUpdate) (*SubsiteOperations, error)
}

func (s *SubsiteService) Operations(ctx context.Context, siteID int64) (*SubsiteOperations, error) {
	if siteID <= 0 {
		return nil, ErrSubsiteInvalid
	}
	return s.repo.(SubsiteOperationsRepository).Operations(ctx, siteID)
}

func (s *SubsiteService) UpdateOperations(ctx context.Context, siteID, adminID int64, in SubsiteOperationUpdate) (*SubsiteOperations, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if siteID <= 0 || adminID <= 0 || in.Revision < 0 || in.Reason == "" || !subsiteText(in.Reason, 200) {
		return nil, ErrSubsiteInvalid
	}
	for _, amount := range []float64{in.DailyLimitUSD, in.LowSupplyUSD} {
		if amount < 0 || amount > 1_000_000 || math.Round(amount*100)/100 != amount {
			return nil, ErrSubsiteInvalid
		}
	}
	if in.Rates == nil {
		return nil, ErrSubsiteGroupInvalid
	}
	seen := make(map[int64]bool, len(in.Rates))
	for _, rate := range in.Rates {
		if err := validateSubsiteRate(seen, rate.GroupID, rate.Supply); err != nil {
			return nil, err
		}
	}
	return s.repo.(SubsiteOperationsRepository).UpdateOperations(ctx, siteID, adminID, in)
}
