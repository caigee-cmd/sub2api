package repository

import (
	"context"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// 每日模型用量计数器 Redis 实现。
//
// 设计说明：
//   - key：model_daily:{uid}:{gid}:{ruleKey}:{day}，day 为配置时区的自然日（YYYYMMDD）。
//   - 一个 hash 两个字段：r（请求数）、t（token 数），HINCRBY 原子累加。
//   - TTL：service.ModelDailyUsageTTL（48h），覆盖当天窗口并留出时区漂移余量。
//   - TxPipeline (MULTI/EXEC) 保证累加与续期同批提交，兼容 Redis Cluster（单 key）。
const modelDailyUsageKeyPrefix = "model_daily:"

type modelDailyUsageCacheImpl struct {
	rdb *redis.Client
}

// NewModelDailyUsageCache 创建每日模型用量计数器。
func NewModelDailyUsageCache(rdb *redis.Client) service.ModelDailyUsageCache {
	return &modelDailyUsageCacheImpl{rdb: rdb}
}

func modelDailyUsageKey(userID, groupID int64, ruleKey, day string) string {
	return fmt.Sprintf("%s%d:%d:%s:%s", modelDailyUsageKeyPrefix, userID, groupID, ruleKey, day)
}

// GetModelDailyUsage 只读返回当日已用请求数与 token 数；无记录返回 0, 0。
func (c *modelDailyUsageCacheImpl) GetModelDailyUsage(ctx context.Context, userID, groupID int64, ruleKey, day string) (int64, int64, error) {
	values, err := c.rdb.HMGet(ctx, modelDailyUsageKey(userID, groupID, ruleKey, day), "r", "t").Result()
	if err != nil {
		return 0, 0, fmt.Errorf("model daily usage get: %w", err)
	}
	return redisInt64(values, 0), redisInt64(values, 1), nil
}

// AddModelDailyUsage 原子累加请求数与 token 数，并刷新过期时间。
func (c *modelDailyUsageCacheImpl) AddModelDailyUsage(ctx context.Context, userID, groupID int64, ruleKey, day string, requests, tokens int64) error {
	key := modelDailyUsageKey(userID, groupID, ruleKey, day)
	pipe := c.rdb.TxPipeline()
	if requests != 0 {
		pipe.HIncrBy(ctx, key, "r", requests)
	}
	if tokens != 0 {
		pipe.HIncrBy(ctx, key, "t", tokens)
	}
	pipe.Expire(ctx, key, service.ModelDailyUsageTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("model daily usage add: %w", err)
	}
	return nil
}

// redisInt64 把 HMGET 返回的第 i 个值解析为 int64；缺失或无法解析返回 0。
func redisInt64(values []any, i int) int64 {
	if i >= len(values) || values[i] == nil {
		return 0
	}
	s, ok := values[i].(string)
	if !ok {
		return 0
	}
	var n int64
	if _, err := fmt.Sscan(s, &n); err != nil {
		return 0
	}
	return n
}
