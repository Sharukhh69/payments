package risk

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// RedisVelocityStore implements sliding-window velocity tracking using Redis sorted sets.
type RedisVelocityStore struct {
	client *redis.Client
}

// NewRedisVelocityStore creates a Redis-backed VelocityStore.
func NewRedisVelocityStore(client *redis.Client) *RedisVelocityStore {
	return &RedisVelocityStore{client: client}
}

var velocityLua = redis.NewScript(`
local key = KEYS[1]
local now_ms = tonumber(ARGV[1])
local cutoff_ms = tonumber(ARGV[2])
local member = ARGV[3]
local ttl_ms = tonumber(ARGV[4])

redis.call('ZREMRANGEBYSCORE', key, '-inf', cutoff_ms - 1)
redis.call('ZADD', key, now_ms, member)
redis.call('PEXPIRE', key, ttl_ms)

local items = redis.call('ZRANGE', key, 0, -1)
return items
`)

func (r *RedisVelocityStore) RecordAndCheck(ctx context.Context, key string, window time.Duration, amount int64, now time.Time) (int64, int64, error) {
	nowMs := now.UTC().UnixMilli()
	cutoffMs := now.UTC().Add(-window).UnixMilli()
	ttlMs := window.Milliseconds() + 1000
	if ttlMs < 1000 {
		ttlMs = 1000
	}
	member := fmt.Sprintf("%d:%s", amount, uuid.NewString())

	res, err := velocityLua.Run(ctx, r.client, []string{key}, nowMs, cutoffMs, member, ttlMs).StringSlice()
	if err != nil {
		return 0, 0, fmt.Errorf("redis velocity script: %w", err)
	}

	var vol int64
	for _, item := range res {
		amtStr, _, ok := strings.Cut(item, ":")
		if !ok {
			continue
		}
		amt, err := strconv.ParseInt(amtStr, 10, 64)
		if err == nil {
			vol += amt
		}
	}
	return int64(len(res)), vol, nil
}
