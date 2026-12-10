package schedule

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisLocker implementa Locker com SET NX — use com OnOneServer quando a
// aplicação roda em várias réplicas.
type RedisLocker struct{ rdb *redis.Client }

// NewRedisLocker cria a trava sobre um client Redis já conectado.
func NewRedisLocker(rdb *redis.Client) *RedisLocker { return &RedisLocker{rdb: rdb} }

// TryLock obtém key por ttl se ninguém a tiver.
func (l *RedisLocker) TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return l.rdb.SetNX(ctx, key, "1", ttl).Result()
}
