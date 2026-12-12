package session

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// RegisterType registra um tipo próprio guardado em sessão (sess.Set) para
// o backend Redis, que serializa os valores com encoding/gob. Tipos básicos
// (string, números, bool, time.Time) já funcionam sem registro.
//
//	func init() { session.RegisterType(&MeuCarrinho{}) }
func RegisterType(v any) { gob.Register(v) }

func init() {
	gob.Register(time.Time{})
	gob.Register(map[string]any{})
	gob.Register([]any{})
	gob.Register([]string{})
}

const (
	redisSessPrefix = "kyrux:sess:"
	redisKeyPrefix  = "kyrux:sesskey:"
	redisOpTimeout  = 2 * time.Second
)

// redisBackend guarda cada sessão numa chave com TTL (o próprio Redis expira
// as abandonadas) e, por usuário, um sorted set com os ids das sessões
// ordenados pela expiração — para o limite de sessões por usuário.
type redisBackend struct {
	rdb *redis.Client
}

// NewRedisStore cria um store de sessões no Redis em addr (password
// opcional): as sessões sobrevivem a restarts e valem em todas as réplicas.
// Faz PING antes de devolver.
func NewRedisStore(ttl time.Duration, addr, password string) (*Store, error) {
	rdb := redis.NewClient(&redis.Options{Addr: addr, Password: password})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		rdb.Close()
		return nil, fmt.Errorf("session: conectar ao redis em %s: %w", addr, err)
	}
	return NewStoreWithRedis(ttl, rdb), nil
}

// NewStoreWithRedis cria o store sobre um cliente Redis já aberto.
func NewStoreWithRedis(ttl time.Duration, rdb *redis.Client) *Store {
	return &Store{
		sessions:  map[string]*Session{},
		byKey:     map[string][]string{},
		ttl:       ttl,
		maxTotal:  DefaultMaxTotal,
		maxAnon:   int(DefaultMaxTotal * DefaultAnonShare),
		maxPerKey: DefaultMaxPerKey,
		backend:   &redisBackend{rdb: rdb},
	}
}

// RedisClient devolve o cliente Redis do store (nil no store em memória) —
// usado pelo bootstrap para guardar a revogação de tokens no mesmo Redis.
func (s *Store) RedisClient() *redis.Client {
	if b, ok := s.backend.(*redisBackend); ok {
		return b.rdb
	}
	return nil
}

type wireSession struct {
	UserKey string
	Values  map[string]any
	Expires time.Time
}

func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), redisOpTimeout)
}

func (b *redisBackend) save(s *Session) error {
	s.mu.RLock()
	w := wireSession{UserKey: s.UserKey, Values: s.Values, Expires: s.Expires}
	var buf bytes.Buffer
	err := gob.NewEncoder(&buf).Encode(&w)
	s.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("session: valor não serializável (registre o tipo com session.RegisterType): %w", err)
	}
	ttl := time.Until(s.Expires)
	if ttl <= 0 {
		return nil
	}
	ctx, cancel := opCtx()
	defer cancel()
	return b.rdb.Set(ctx, redisSessPrefix+s.ID, buf.Bytes(), ttl).Err()
}

func (b *redisBackend) load(id string) (*Session, bool, error) {
	ctx, cancel := opCtx()
	defer cancel()
	data, err := b.rdb.Get(ctx, redisSessPrefix+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var w wireSession
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&w); err != nil {
		return nil, false, err
	}
	if w.Values == nil {
		w.Values = map[string]any{}
	}
	return &Session{ID: id, UserKey: w.UserKey, Values: w.Values, Expires: w.Expires}, true, nil
}

func (b *redisBackend) delete(id string) error {
	ctx, cancel := opCtx()
	defer cancel()
	return b.rdb.Del(ctx, redisSessPrefix+id).Err()
}

func (b *redisBackend) addToKey(key, id string, expires time.Time, maxPerKey int) ([]string, error) {
	ctx, cancel := opCtx()
	defer cancel()
	zkey := redisKeyPrefix + key
	now := float64(time.Now().Unix())
	pipe := b.rdb.TxPipeline()
	pipe.ZRemRangeByScore(ctx, zkey, "-inf", strconv.FormatFloat(now, 'f', 0, 64))
	pipe.ZAdd(ctx, zkey, redis.Z{Score: float64(expires.Unix()), Member: id})
	pipe.ExpireAt(ctx, zkey, expires)
	all := pipe.ZRange(ctx, zkey, 0, -1)
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	ids := all.Val()
	if len(ids) <= maxPerKey {
		return nil, nil
	}
	excess := ids[:len(ids)-maxPerKey] // mais antigos primeiro (menor expiração)
	if err := b.rdb.ZRem(ctx, zkey, toAny(excess)...).Err(); err != nil {
		return nil, err
	}
	return excess, nil
}

func (b *redisBackend) removeFromKey(key, id string) error {
	ctx, cancel := opCtx()
	defer cancel()
	return b.rdb.ZRem(ctx, redisKeyPrefix+key, id).Err()
}

func (b *redisBackend) idsForKey(key string) ([]string, error) {
	ctx, cancel := opCtx()
	defer cancel()
	return b.rdb.ZRange(ctx, redisKeyPrefix+key, 0, -1).Result()
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
