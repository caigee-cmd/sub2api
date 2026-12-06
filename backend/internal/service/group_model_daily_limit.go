package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

// GroupModelDailyLimit 是分组级「每用户每日模型限额」规则，持久化与 service 共用 domain 类型。
type GroupModelDailyLimit = domain.GroupModelDailyLimit

const (
	maxGroupModelDailyLimits          = 64
	maxGroupModelDailyLimitMessageLen = 200

	// ModelDailyUsageTTL 覆盖当天窗口并留出时区/时钟漂移余量。
	ModelDailyUsageTTL = 48 * time.Hour

	modelDailyDayLayout   = "20060102"
	modelDailyRedisBudget = 2 * time.Second
)

// ErrModelDailyLimitExceeded 用户在该分组内对某模型的当日限额已用完。
// 网关映射为 HTTP 429 + Retry-After（距次日 0 点的秒数）。
var ErrModelDailyLimitExceeded = infraerrors.TooManyRequests("MODEL_DAILY_LIMIT_EXCEEDED", "daily model limit exceeded")

// ModelDailyUsageCache 记录 (用户, 分组, 规则, 自然日) 的请求数与 token 数。
// 实现必须对多实例安全（原子累加），读取不得修改状态。
type ModelDailyUsageCache interface {
	// GetModelDailyUsage 只读返回当日已用请求数与 token 数；无记录返回 0, 0。
	GetModelDailyUsage(ctx context.Context, userID, groupID int64, ruleKey, day string) (requests, tokens int64, err error)
	// AddModelDailyUsage 原子累加，并保证键带有 ModelDailyUsageTTL 的过期时间。
	AddModelDailyUsage(ctx context.Context, userID, groupID int64, ruleKey, day string, requests, tokens int64) error
}

// NormalizeGroupModelDailyLimits 归一化管理端提交的限额规则：条目 TrimSpace，
// 模型名不可为空、不可按小写重复，requests/tokens 不可为负且至少一个大于 0。
func NormalizeGroupModelDailyLimits(raw []GroupModelDailyLimit) ([]GroupModelDailyLimit, error) {
	if len(raw) == 0 {
		return []GroupModelDailyLimit{}, nil
	}
	if len(raw) > maxGroupModelDailyLimits {
		return nil, invalidModelDailyLimits("cannot exceed %d rules", maxGroupModelDailyLimits)
	}
	out := make([]GroupModelDailyLimit, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, rule := range raw {
		rule.Model = strings.TrimSpace(rule.Model)
		rule.Message = strings.TrimSpace(rule.Message)
		if rule.Model == "" {
			return nil, invalidModelDailyLimits("rule %d: model is required", i+1)
		}
		if rule.Requests < 0 || rule.Tokens < 0 {
			return nil, invalidModelDailyLimits("rule %d (%s): requests and tokens cannot be negative", i+1, rule.Model)
		}
		if rule.Requests == 0 && rule.Tokens == 0 {
			return nil, invalidModelDailyLimits("rule %d (%s): set requests or tokens", i+1, rule.Model)
		}
		if len([]rune(rule.Message)) > maxGroupModelDailyLimitMessageLen {
			return nil, invalidModelDailyLimits("rule %d (%s): message cannot exceed %d characters", i+1, rule.Model, maxGroupModelDailyLimitMessageLen)
		}
		key := modelDailyRuleKey(&rule)
		if _, dup := seen[key]; dup {
			return nil, invalidModelDailyLimits("rule %d: duplicate model %q", i+1, rule.Model)
		}
		seen[key] = struct{}{}
		out = append(out, rule)
	}
	return out, nil
}

func invalidModelDailyLimits(format string, args ...any) error {
	return infraerrors.BadRequest("INVALID_MODEL_DAILY_LIMITS", "invalid model daily limits: "+fmt.Sprintf(format, args...))
}

// MatchModelDailyLimit 返回客户端请求模型命中的限额规则；精确条目优先于通配条目，
// 同类条目按配置顺序取第一条。模型名等价规则与白名单一致（models/ 前缀、-thinking 等）。
func (g *Group) MatchModelDailyLimit(model string) *GroupModelDailyLimit {
	if g == nil || len(g.ModelDailyLimits) == 0 {
		return nil
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	candidates := groupModelAllowlistCandidates(model)
	var wildcard *GroupModelDailyLimit
	for i := range g.ModelDailyLimits {
		rule := &g.ModelDailyLimits[i]
		pattern := strings.TrimSpace(rule.Model)
		if pattern == "" {
			continue
		}
		for _, candidate := range candidates {
			if !groupAllowlistPatternMatches(pattern, candidate) {
				continue
			}
			if !strings.Contains(pattern, "*") {
				return rule
			}
			if wildcard == nil {
				wildcard = rule
			}
			break
		}
	}
	return wildcard
}

func modelDailyRuleKey(rule *GroupModelDailyLimit) string {
	return strings.ToLower(strings.TrimSpace(rule.Model))
}

func modelDailyDay(now time.Time) string {
	return timezone.StartOfDay(now).Format(modelDailyDayLayout)
}

// ModelDailyLimitRetryAfterSeconds 返回距下一个自然日 0 点的秒数（至少 1）。
func ModelDailyLimitRetryAfterSeconds(now time.Time) int {
	resetAt := timezone.StartOfDay(now).AddDate(0, 0, 1)
	seconds := int(resetAt.Sub(now).Seconds())
	if seconds < 1 {
		return 1
	}
	return seconds
}

// SetModelDailyUsageCache 注入每日模型用量计数器；未注入时限额检查与累加都是空操作。
func (s *BillingCacheService) SetModelDailyUsageCache(cache ModelDailyUsageCache) {
	s.modelDailyUsage = cache
}

// CheckModelDailyLimit 在请求进入调度前检查 (用户, 分组, 模型) 的当日限额。
// 只读计数，超限返回 ErrModelDailyLimitExceeded；Redis 故障一律放行并告警。
// 不区分余额/订阅模式：免费模型的订阅用户同样受限。
func (s *BillingCacheService) CheckModelDailyLimit(ctx context.Context, user *User, group *Group, model string) error {
	if s == nil || s.modelDailyUsage == nil || user == nil || group == nil {
		return nil
	}
	rule := group.MatchModelDailyLimit(model)
	if rule == nil {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, modelDailyRedisBudget)
	defer cancel()
	requests, tokens, err := s.modelDailyUsage.GetModelDailyUsage(readCtx, user.ID, group.ID, modelDailyRuleKey(rule), modelDailyDay(timezone.Now()))
	if err != nil {
		logger.LegacyPrintf("service.billing_cache", "Warning: model daily usage read failed for user=%d group=%d model=%s: %v", user.ID, group.ID, model, err)
		return nil
	}
	switch {
	case rule.Requests > 0 && requests >= rule.Requests:
		return newModelDailyLimitError(rule, model, "requests", requests, rule.Requests)
	case rule.Tokens > 0 && tokens >= rule.Tokens:
		return newModelDailyLimitError(rule, model, "tokens", tokens, rule.Tokens)
	}
	return nil
}

// RecordModelDailyUsage 在一次请求计费成功后累加当日用量（1 次请求 + tokens）。
// 失败只告警，不影响计费；未命中规则时不写 Redis。
func (s *BillingCacheService) RecordModelDailyUsage(ctx context.Context, userID int64, group *Group, model string, tokens int64) {
	if s == nil || s.modelDailyUsage == nil || group == nil || userID <= 0 {
		return
	}
	rule := group.MatchModelDailyLimit(model)
	if rule == nil {
		return
	}
	if tokens < 0 {
		tokens = 0
	}
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	writeCtx, cancel := context.WithTimeout(base, modelDailyRedisBudget)
	defer cancel()
	if err := s.modelDailyUsage.AddModelDailyUsage(writeCtx, userID, group.ID, modelDailyRuleKey(rule), modelDailyDay(timezone.Now()), 1, tokens); err != nil {
		logger.LegacyPrintf("service.billing_cache", "Warning: model daily usage write failed for user=%d group=%d model=%s: %v", userID, group.ID, model, err)
	}
}

func newModelDailyLimitError(rule *GroupModelDailyLimit, model, limitType string, used, limit int64) error {
	unit := "requests"
	if limitType == "tokens" {
		unit = "tokens"
	}
	message := fmt.Sprintf("Daily %s limit for model %s in this group has been reached (%d/%d %s). It resets at midnight.",
		strings.TrimSuffix(unit, "s"), strings.TrimSpace(model), used, limit, unit)
	if rule.Message != "" {
		message += " " + rule.Message
	}
	err := infraerrors.Clone(ErrModelDailyLimitExceeded)
	err.Message = message
	return err.WithMetadata(map[string]string{
		"model":      strings.TrimSpace(model),
		"limit_type": limitType,
		"limit":      fmt.Sprintf("%d", limit),
		"used":       fmt.Sprintf("%d", used),
	})
}

// recordModelDailyUsageAfterBilling 在一次请求计费成功落库后累加分组每日模型限额用量。
// 模型名取客户端请求的公开模型名（RequestedModel，缺省回退 Model），与限额规则口径一致；
// token 统计 input + output + cache creation，不含 cache read。
func recordModelDailyUsageAfterBilling(ctx context.Context, p *postUsageBillingParams, deps *billingDeps, usageLog *UsageLog) {
	if p == nil || deps == nil || deps.billingCacheService == nil || usageLog == nil || p.User == nil || p.APIKey == nil || p.APIKey.Group == nil {
		return
	}
	if len(p.APIKey.Group.ModelDailyLimits) == 0 {
		return
	}
	model := strings.TrimSpace(usageLog.RequestedModel)
	if model == "" {
		model = usageLog.Model
	}
	tokens := int64(usageLog.InputTokens) + int64(usageLog.OutputTokens) + int64(usageLog.CacheCreationTokens)
	deps.billingCacheService.RecordModelDailyUsage(ctx, p.User.ID, p.APIKey.Group, model, tokens)
}
