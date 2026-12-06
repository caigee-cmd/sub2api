package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type fakeModelDailyUsageCache struct {
	mu       sync.Mutex
	requests map[string]int64
	tokens   map[string]int64
	getErr   error
	addErr   error
}

func newFakeModelDailyUsageCache() *fakeModelDailyUsageCache {
	return &fakeModelDailyUsageCache{requests: map[string]int64{}, tokens: map[string]int64{}}
}

func fakeKey(userID, groupID int64, ruleKey, day string) string {
	return fmt.Sprintf("%d:%d:%s:%s", userID, groupID, ruleKey, day)
}

func (f *fakeModelDailyUsageCache) GetModelDailyUsage(_ context.Context, userID, groupID int64, ruleKey, day string) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return 0, 0, f.getErr
	}
	k := fakeKey(userID, groupID, ruleKey, day)
	return f.requests[k], f.tokens[k], nil
}

func (f *fakeModelDailyUsageCache) AddModelDailyUsage(_ context.Context, userID, groupID int64, ruleKey, day string, requests, tokens int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addErr != nil {
		return f.addErr
	}
	k := fakeKey(userID, groupID, ruleKey, day)
	f.requests[k] += requests
	f.tokens[k] += tokens
	return nil
}

func TestNormalizeGroupModelDailyLimits(t *testing.T) {
	t.Run("empty returns empty slice", func(t *testing.T) {
		out, err := NormalizeGroupModelDailyLimits(nil)
		require.NoError(t, err)
		require.NotNil(t, out)
		require.Empty(t, out)
	})
	t.Run("trims fields", func(t *testing.T) {
		out, err := NormalizeGroupModelDailyLimits([]GroupModelDailyLimit{{Model: " hy4-preview ", Requests: 100, Message: " upgrade "}})
		require.NoError(t, err)
		require.Equal(t, []GroupModelDailyLimit{{Model: "hy4-preview", Requests: 100, Message: "upgrade"}}, out)
	})
	rejects := map[string][]GroupModelDailyLimit{
		"blank model":       {{Model: " ", Requests: 1}},
		"negative requests": {{Model: "a", Requests: -1}},
		"negative tokens":   {{Model: "a", Tokens: -1}},
		"no limit set":      {{Model: "a"}},
		"duplicate by case": {{Model: "A", Requests: 1}, {Model: "a", Tokens: 2}},
		"message too long":  {{Model: "a", Requests: 1, Message: string(make([]rune, maxGroupModelDailyLimitMessageLen+1))}},
	}
	for name, rules := range rejects {
		t.Run("rejects "+name, func(t *testing.T) {
			if name == "message too long" {
				long := make([]rune, maxGroupModelDailyLimitMessageLen+1)
				for i := range long {
					long[i] = 'x'
				}
				rules[0].Message = string(long)
			}
			_, err := NormalizeGroupModelDailyLimits(rules)
			require.Error(t, err)
			require.Equal(t, "INVALID_MODEL_DAILY_LIMITS", infraerrors.Reason(err))
		})
	}
	t.Run("rejects too many rules", func(t *testing.T) {
		rules := make([]GroupModelDailyLimit, maxGroupModelDailyLimits+1)
		for i := range rules {
			rules[i] = GroupModelDailyLimit{Model: fmt.Sprintf("m%d", i), Requests: 1}
		}
		_, err := NormalizeGroupModelDailyLimits(rules)
		require.Error(t, err)
	})
}

func TestMatchModelDailyLimit(t *testing.T) {
	g := &Group{ModelDailyLimits: []GroupModelDailyLimit{
		{Model: "hy4-*", Requests: 10},
		{Model: "hy4-preview", Requests: 5},
		{Model: "gpt-*", Tokens: 100},
	}}
	require.Equal(t, int64(5), g.MatchModelDailyLimit("hy4-preview").Requests, "exact beats wildcard")
	require.Equal(t, int64(5), g.MatchModelDailyLimit("HY4-Preview").Requests, "case-insensitive")
	require.Equal(t, int64(10), g.MatchModelDailyLimit("hy4-mini").Requests)
	require.Equal(t, int64(100), g.MatchModelDailyLimit("gpt-6-astra").Tokens)
	require.Nil(t, g.MatchModelDailyLimit("claude-sonnet"))
	require.Nil(t, g.MatchModelDailyLimit(""))
	require.Nil(t, (*Group)(nil).MatchModelDailyLimit("hy4-preview"))
	require.Nil(t, (&Group{}).MatchModelDailyLimit("hy4-preview"))
}

func TestModelDailyLimitRetryAfterSeconds(t *testing.T) {
	now := time.Now()
	seconds := ModelDailyLimitRetryAfterSeconds(now)
	require.GreaterOrEqual(t, seconds, 1)
	require.LessOrEqual(t, seconds, 24*3600+1)
}

func TestCheckAndRecordModelDailyLimit(t *testing.T) {
	ctx := context.Background()
	user := &User{ID: 782}
	group := &Group{ID: 26, ModelDailyLimits: []GroupModelDailyLimit{
		{Model: "hy4-preview", Requests: 2, Message: "Upgrade to PRO for unlimited use."},
	}}

	t.Run("nil cache and nil args are no-ops", func(t *testing.T) {
		svc := &BillingCacheService{}
		require.NoError(t, svc.CheckModelDailyLimit(ctx, user, group, "hy4-preview"))
		svc.RecordModelDailyUsage(ctx, user.ID, group, "hy4-preview", 10)
		var nilSvc *BillingCacheService
		require.NoError(t, nilSvc.CheckModelDailyLimit(ctx, user, group, "hy4-preview"))
	})

	t.Run("blocks after request limit and counts per user", func(t *testing.T) {
		cache := newFakeModelDailyUsageCache()
		svc := &BillingCacheService{}
		svc.SetModelDailyUsageCache(cache)

		require.NoError(t, svc.CheckModelDailyLimit(ctx, user, group, "hy4-preview"))
		svc.RecordModelDailyUsage(ctx, user.ID, group, "hy4-preview", 500)
		require.NoError(t, svc.CheckModelDailyLimit(ctx, user, group, "hy4-preview"))
		svc.RecordModelDailyUsage(ctx, user.ID, group, "hy4-preview", 500)

		err := svc.CheckModelDailyLimit(ctx, user, group, "hy4-preview")
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrModelDailyLimitExceeded))
		appErr := infraerrors.FromError(err)
		require.Equal(t, "requests", appErr.Metadata["limit_type"])
		require.Equal(t, "2", appErr.Metadata["limit"])
		require.Equal(t, "hy4-preview", appErr.Metadata["model"])
		require.Contains(t, appErr.Message, "Upgrade to PRO")

		other := &User{ID: 1}
		require.NoError(t, svc.CheckModelDailyLimit(ctx, other, group, "hy4-preview"), "another user is unaffected")
		require.NoError(t, svc.CheckModelDailyLimit(ctx, user, group, "gpt-6-astra"), "unmatched model is unaffected")
	})

	t.Run("blocks on token limit", func(t *testing.T) {
		cache := newFakeModelDailyUsageCache()
		svc := &BillingCacheService{}
		svc.SetModelDailyUsageCache(cache)
		tokenGroup := &Group{ID: 26, ModelDailyLimits: []GroupModelDailyLimit{{Model: "hy4-*", Tokens: 1000}}}

		svc.RecordModelDailyUsage(ctx, user.ID, tokenGroup, "hy4-preview", 1000)
		err := svc.CheckModelDailyLimit(ctx, user, tokenGroup, "hy4-preview")
		require.True(t, errors.Is(err, ErrModelDailyLimitExceeded))
		require.Equal(t, "tokens", infraerrors.FromError(err).Metadata["limit_type"])
	})

	t.Run("wildcard rule shares one counter across models", func(t *testing.T) {
		cache := newFakeModelDailyUsageCache()
		svc := &BillingCacheService{}
		svc.SetModelDailyUsageCache(cache)
		wild := &Group{ID: 26, ModelDailyLimits: []GroupModelDailyLimit{{Model: "hy4-*", Requests: 2}}}

		svc.RecordModelDailyUsage(ctx, user.ID, wild, "hy4-preview", 1)
		svc.RecordModelDailyUsage(ctx, user.ID, wild, "hy4-mini", 1)
		require.Error(t, svc.CheckModelDailyLimit(ctx, user, wild, "hy4-preview"))
	})

	t.Run("redis read failure fails open", func(t *testing.T) {
		cache := newFakeModelDailyUsageCache()
		cache.getErr = errors.New("redis down")
		svc := &BillingCacheService{}
		svc.SetModelDailyUsageCache(cache)
		require.NoError(t, svc.CheckModelDailyLimit(ctx, user, group, "hy4-preview"))
	})

	t.Run("redis write failure does not panic", func(t *testing.T) {
		cache := newFakeModelDailyUsageCache()
		cache.addErr = errors.New("redis down")
		svc := &BillingCacheService{}
		svc.SetModelDailyUsageCache(cache)
		svc.RecordModelDailyUsage(ctx, user.ID, group, "hy4-preview", 1)
	})

	t.Run("negative tokens are clamped", func(t *testing.T) {
		cache := newFakeModelDailyUsageCache()
		svc := &BillingCacheService{}
		svc.SetModelDailyUsageCache(cache)
		svc.RecordModelDailyUsage(ctx, user.ID, group, "hy4-preview", -50)
		_, tokens, err := cache.GetModelDailyUsage(ctx, user.ID, group.ID, "hy4-preview", modelDailyDay(time.Now()))
		require.NoError(t, err)
		require.Equal(t, int64(0), tokens)
	})
}
