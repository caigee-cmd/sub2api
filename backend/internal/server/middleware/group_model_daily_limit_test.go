package middleware

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type fakeDailyUsageCache struct {
	mu       sync.Mutex
	requests map[string]int64
	tokens   map[string]int64
	getErr   error
}

func newFakeDailyUsageCache() *fakeDailyUsageCache {
	return &fakeDailyUsageCache{requests: map[string]int64{}, tokens: map[string]int64{}}
}

func (f *fakeDailyUsageCache) key(userID, groupID int64, ruleKey string) string {
	return fmt.Sprintf("%d:%d:%s", userID, groupID, ruleKey)
}

func (f *fakeDailyUsageCache) GetModelDailyUsage(_ context.Context, userID, groupID int64, ruleKey, _ string) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return 0, 0, f.getErr
	}
	k := f.key(userID, groupID, ruleKey)
	return f.requests[k], f.tokens[k], nil
}

func (f *fakeDailyUsageCache) AddModelDailyUsage(_ context.Context, userID, groupID int64, ruleKey, _ string, requests, tokens int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.key(userID, groupID, ruleKey)
	f.requests[k] += requests
	f.tokens[k] += tokens
	return nil
}

func newDailyLimitBillingCache(t *testing.T, cache service.ModelDailyUsageCache) *service.BillingCacheService {
	t.Helper()
	svc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(svc.Stop)
	svc.SetModelDailyUsageCache(cache)
	return svc
}

func dailyLimitAPIKey(limits ...service.GroupModelDailyLimit) *service.APIKey {
	return &service.APIKey{
		ID:   9,
		User: &service.User{ID: 7},
		Group: &service.Group{
			ID:               3,
			Platform:         service.PlatformAnthropic,
			ModelDailyLimits: limits,
		},
	}
}

func newDailyLimitRouter(apiKey *service.APIKey, billing *service.BillingCacheService) (*gin.Engine, *int) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handled := 0
	router.Use(func(c *gin.Context) {
		if apiKey != nil {
			c.Set(string(ContextKeyAPIKey), apiKey)
		}
		c.Next()
	})
	router.Use(GroupModelDailyLimit(billing))
	router.POST("/v1/messages", func(c *gin.Context) {
		handled++
		c.Status(http.StatusOK)
	})
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		handled++
		c.Status(http.StatusOK)
	})
	return router, &handled
}

func TestGroupModelDailyLimitBlocksWhenRequestsExhausted(t *testing.T) {
	cache := newFakeDailyUsageCache()
	billing := newDailyLimitBillingCache(t, cache)
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "hy4-preview", Requests: 2, Message: "明天再来"})
	router, handled := newDailyLimitRouter(key, billing)

	body := `{"model":"hy4-preview"}`
	for i := 0; i < 2; i++ {
		w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", body)
		require.Equal(t, http.StatusOK, w.Code)
		billing.RecordModelDailyUsage(context.Background(), key.User.ID, key.Group, "hy4-preview", 100)
	}

	w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", body)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.NotEmpty(t, w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), "hy4-preview")
	require.Contains(t, w.Body.String(), "明天再来")
	require.Contains(t, w.Body.String(), "model_daily_limit_exceeded")
	require.Equal(t, 2, *handled)
}

func TestGroupModelDailyLimitBlocksWhenTokensExhausted(t *testing.T) {
	cache := newFakeDailyUsageCache()
	billing := newDailyLimitBillingCache(t, cache)
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "hy4-*", Tokens: 1000})
	router, handled := newDailyLimitRouter(key, billing)

	billing.RecordModelDailyUsage(context.Background(), key.User.ID, key.Group, "hy4-preview", 1000)

	w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", `{"model":"hy4-preview"}`)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, 0, *handled)
}

func TestGroupModelDailyLimitMessagesEndpointUsesAnthropicShape(t *testing.T) {
	cache := newFakeDailyUsageCache()
	billing := newDailyLimitBillingCache(t, cache)
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "claude-opus-4.6", Requests: 1})
	router, _ := newDailyLimitRouter(key, billing)
	billing.RecordModelDailyUsage(context.Background(), key.User.ID, key.Group, "claude-opus-4.6", 10)

	w := doJSON(t, router, http.MethodPost, "/v1/messages", `{"model":"claude-opus-4.6"}`)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Contains(t, w.Body.String(), `"type":"error"`)
	require.Contains(t, w.Body.String(), "rate_limit_error")
}

func TestGroupModelDailyLimitOtherModelUnaffected(t *testing.T) {
	cache := newFakeDailyUsageCache()
	billing := newDailyLimitBillingCache(t, cache)
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "hy4-preview", Requests: 1})
	router, handled := newDailyLimitRouter(key, billing)
	billing.RecordModelDailyUsage(context.Background(), key.User.ID, key.Group, "hy4-preview", 10)

	w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-5"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, *handled)
}

func TestGroupModelDailyLimitIsPerUser(t *testing.T) {
	cache := newFakeDailyUsageCache()
	billing := newDailyLimitBillingCache(t, cache)
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "hy4-preview", Requests: 1})
	router, _ := newDailyLimitRouter(key, billing)
	// 另一个用户用完额度不影响当前用户。
	billing.RecordModelDailyUsage(context.Background(), 999, key.Group, "hy4-preview", 10)

	w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", `{"model":"hy4-preview"}`)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestGroupModelDailyLimitFailsOpenOnRedisError(t *testing.T) {
	cache := newFakeDailyUsageCache()
	cache.getErr = fmt.Errorf("redis down")
	billing := newDailyLimitBillingCache(t, cache)
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "hy4-preview", Requests: 1})
	router, handled := newDailyLimitRouter(key, billing)

	w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", `{"model":"hy4-preview"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, *handled)
}

func TestGroupModelDailyLimitNoRulesDoesNotReadBody(t *testing.T) {
	billing := newDailyLimitBillingCache(t, newFakeDailyUsageCache())
	router, handled := newDailyLimitRouter(dailyLimitAPIKey(), billing)

	body := &readTrackingBody{Reader: strings.NewReader(`{"model":"hy4-preview"}`)}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, *handled)
	require.False(t, body.read, "no rules: middleware must not read the request body")
}

func TestGroupModelDailyLimitNilBillingCachePassesThrough(t *testing.T) {
	key := dailyLimitAPIKey(service.GroupModelDailyLimit{Model: "hy4-preview", Requests: 1})
	router, handled := newDailyLimitRouter(key, nil)

	w := doJSON(t, router, http.MethodPost, "/v1/chat/completions", `{"model":"hy4-preview"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, *handled)
}
