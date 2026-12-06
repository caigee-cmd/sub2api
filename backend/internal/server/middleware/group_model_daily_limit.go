package middleware

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// GroupModelDailyLimit 是分组级「每用户每日模型限额」准入中间件。
//
// 挂载位置：紧跟 GroupModelAllowlist（apiKeyAuth 之后、compositeTarget 之前），
// 只看客户端书写的公开模型名，与限额规则的配置口径一致。
//
// 行为：
//   - 快速路径：未绑定分组、分组未配置限额或 billingCache 为空时直接放行，不读请求体。
//   - Responses WebSocket 入口跳过（长连接的模型在帧里，本中间件看不到）。
//   - 模型提取沿用白名单中间件：路由参数 / 请求体候选集 / 查询参数；提取不到放行。
//   - 超限：返回 429 + Retry-After（距次日 0 点），错误信息带模型、额度与重置提示。
//   - Redis 故障 fail-open（由 CheckModelDailyLimit 保证）。
//
// 本中间件只读计数；累加发生在计费成功之后（RecordModelDailyUsage）。
func GroupModelDailyLimit(billingCache *service.BillingCacheService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if billingCache == nil {
			c.Next()
			return
		}
		apiKey, ok := GetAPIKeyFromContext(c)
		if !ok || apiKey == nil || apiKey.User == nil || apiKey.Group == nil || len(apiKey.Group.ModelDailyLimits) == 0 {
			c.Next()
			return
		}
		if c.Request == nil || isResponsesWebSocketRoute(c) {
			c.Next()
			return
		}

		var models []string
		if model := groupModelAllowlistModelFromParams(c); model != "" {
			models = []string{model}
		} else {
			switch c.Request.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch:
				candidates, done := groupModelAllowlistModelsFromBody(c)
				if !done {
					return
				}
				models = candidates
			}
			if len(models) == 0 {
				if model := strings.TrimSpace(c.Query("model")); model != "" {
					models = []string{model}
				}
			}
		}

		for _, model := range models {
			err := billingCache.CheckModelDailyLimit(c.Request.Context(), apiKey.User, apiKey.Group, model)
			if err == nil {
				continue
			}
			if !errors.Is(err, service.ErrModelDailyLimitExceeded) {
				// 其他错误按放行处理：限额检查不应成为新的故障点。
				continue
			}
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
			MarkIngressRejected(c, IngressRejectModelDailyLimit)
			c.Header("Retry-After", strconv.Itoa(service.ModelDailyLimitRetryAfterSeconds(timezone.Now())))
			writeModelDailyLimitError(c, infraerrors.Message(err))
			c.Abort()
			return
		}
		c.Next()
	}
}

// writeModelDailyLimitError 按入口协议输出 429：Anthropic / Google / OpenAI 三种格式。
func writeModelDailyLimitError(c *gin.Context, message string) {
	path := ""
	if c.Request != nil && c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	switch {
	case strings.HasPrefix(path, "/v1beta") || strings.HasPrefix(path, "/antigravity/v1beta"):
		GoogleErrorWriter(c, http.StatusTooManyRequests, message)
	case strings.Contains(path, "/messages"):
		c.JSON(http.StatusTooManyRequests, gin.H{
			"type":  "error",
			"error": gin.H{"type": "rate_limit_error", "message": message},
		})
	default:
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": gin.H{
				"message": message,
				"type":    "rate_limit_error",
				"code":    "model_daily_limit_exceeded",
			},
		})
	}
}
