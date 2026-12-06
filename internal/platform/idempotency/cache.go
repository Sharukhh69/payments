package idempotency

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const cacheTTL = time.Hour

type cacheEntry struct {
	Fingerprint []byte `json:"fingerprint"`
	Status      int    `json:"status"`
	Body        []byte `json:"body"`
}

func cacheKey(k Key) string {
	return fmt.Sprintf("idempotency:%s:%s", k.Scope, k.Value)
}

func getFromCache(ctx context.Context, rdb *redis.Client, k Key) (cacheEntry, bool) {
	if rdb == nil {
		return cacheEntry{}, false
	}

	raw, err := rdb.Get(ctx, cacheKey(k)).Bytes()
	if err != nil {
		return cacheEntry{}, false
	}

	var entry cacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return cacheEntry{}, false
	}
	return entry, true
}

func setInCache(ctx context.Context, rdb *redis.Client, k Key, res Response) {
	if rdb == nil {
		return
	}

	payload, err := json.Marshal(cacheEntry{
		Fingerprint: k.Fingerprint,
		Status:      res.StatusCode,
		Body:        res.Body,
	})
	if err != nil {
		return
	}

	_ = rdb.Set(ctx, cacheKey(k), payload, cacheTTL).Err()
}
