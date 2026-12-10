package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrFailedNotFound: id inexistente em Retry/Forget.
var ErrFailedNotFound = errors.New("queue: tarefa falha não encontrada")

// FailedJob é uma tarefa que esgotou as tentativas (ou expirou). Fica
// guardada até Retry, Forget ou Flush.
type FailedJob struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Payload  any       `json:"payload"`
	Chain    []Job     `json:"chain,omitempty"` // tarefas que viriam depois
	Error    string    `json:"error"`
	Attempts int       `json:"attempts"`
	FailedAt time.Time `json:"failed_at"`
}

// FailedStore guarda as tarefas falhas. A fila em memória usa
// MemoryFailedStore; a do Redis, RedisFailedStore (compartilhado entre
// réplicas e visível ao comando queue:failed).
type FailedStore interface {
	Add(FailedJob) error
	All() ([]FailedJob, error) // mais antigas primeiro
	Get(id string) (FailedJob, bool, error)
	Remove(id string) (bool, error)
	Flush() error
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// MemoryFailedStore guarda até Max tarefas (padrão 1000; as mais antigas saem).
type MemoryFailedStore struct {
	Max  int
	mu   sync.Mutex
	jobs []FailedJob
}

func (m *MemoryFailedStore) Add(j FailedJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	max := m.Max
	if max <= 0 {
		max = 1000
	}
	m.jobs = append(m.jobs, j)
	if len(m.jobs) > max {
		m.jobs = append([]FailedJob(nil), m.jobs[len(m.jobs)-max:]...)
	}
	return nil
}

func (m *MemoryFailedStore) All() ([]FailedJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]FailedJob(nil), m.jobs...), nil
}

func (m *MemoryFailedStore) Get(id string) (FailedJob, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.ID == id {
			return j, true, nil
		}
	}
	return FailedJob{}, false, nil
}

func (m *MemoryFailedStore) Remove(id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, j := range m.jobs {
		if j.ID == id {
			m.jobs = append(m.jobs[:i], m.jobs[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryFailedStore) Flush() error {
	m.mu.Lock()
	m.jobs = nil
	m.mu.Unlock()
	return nil
}

// RedisFailedStore guarda as falhas no hash kyrux:queue:failed.
type RedisFailedStore struct {
	Client *redis.Client
	Key    string
}

func NewRedisFailedStore(c *redis.Client) *RedisFailedStore {
	return &RedisFailedStore{Client: c, Key: "kyrux:queue:failed"}
}

func (r *RedisFailedStore) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func (r *RedisFailedStore) Add(j FailedJob) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	ctx, cancel := r.ctx()
	defer cancel()
	return r.Client.HSet(ctx, r.Key, j.ID, b).Err()
}

func (r *RedisFailedStore) All() ([]FailedJob, error) {
	ctx, cancel := r.ctx()
	defer cancel()
	m, err := r.Client.HGetAll(ctx, r.Key).Result()
	if err != nil {
		return nil, err
	}
	out := make([]FailedJob, 0, len(m))
	for _, v := range m {
		var j FailedJob
		if json.Unmarshal([]byte(v), &j) == nil {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].FailedAt.Before(out[b].FailedAt) })
	return out, nil
}

func (r *RedisFailedStore) Get(id string) (FailedJob, bool, error) {
	ctx, cancel := r.ctx()
	defer cancel()
	v, err := r.Client.HGet(ctx, r.Key, id).Result()
	if errors.Is(err, redis.Nil) {
		return FailedJob{}, false, nil
	}
	if err != nil {
		return FailedJob{}, false, err
	}
	var j FailedJob
	if err := json.Unmarshal([]byte(v), &j); err != nil {
		return FailedJob{}, false, err
	}
	return j, true, nil
}

func (r *RedisFailedStore) Remove(id string) (bool, error) {
	ctx, cancel := r.ctx()
	defer cancel()
	n, err := r.Client.HDel(ctx, r.Key, id).Result()
	return n > 0, err
}

func (r *RedisFailedStore) Flush() error {
	ctx, cancel := r.ctx()
	defer cancel()
	return r.Client.Del(ctx, r.Key).Err()
}

// SetFailedStore troca onde as falhas são guardadas (nil desativa).
func (q *Queue) SetFailedStore(s FailedStore) {
	q.mu.Lock()
	q.failed = s
	q.mu.Unlock()
}

// FailedStore devolve o registro de falhas (nil se desativado).
func (q *Queue) Failed() FailedStore {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.failed
}

func (q *Queue) recordFailure(t task, err error) {
	s := q.Failed()
	if s == nil {
		return
	}
	j := FailedJob{ID: newID(), Name: t.name, Payload: t.payload, Chain: t.chain,
		Error: err.Error(), Attempts: t.attempt + 1, FailedAt: time.Now().UTC()}
	if e := s.Add(j); e != nil {
		logf("queue: falha ao registrar tarefa falha %q: %v", t.name, e)
	}
}

// Retry reenfileira a tarefa falha id (tentativas zeradas, encadeamento
// preservado) e a tira do registro.
func (q *Queue) Retry(id string) error {
	s := q.Failed()
	if s == nil {
		return ErrFailedNotFound
	}
	j, ok, err := s.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrFailedNotFound
	}
	if err := q.enqueueTask(task{name: j.Name, payload: j.Payload, chain: j.Chain, enqueuedAt: time.Now()}); err != nil {
		return err
	}
	_, err = s.Remove(id)
	return err
}

// RetryAll reenfileira todas as falhas; devolve quantas foram.
func (q *Queue) RetryAll() (int, error) {
	s := q.Failed()
	if s == nil {
		return 0, nil
	}
	all, err := s.All()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, j := range all {
		if err := q.Retry(j.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Forget apaga a falha id sem reenfileirar.
func (q *Queue) Forget(id string) error {
	s := q.Failed()
	if s == nil {
		return ErrFailedNotFound
	}
	ok, err := s.Remove(id)
	if err == nil && !ok {
		err = ErrFailedNotFound
	}
	return err
}

// FlushFailed apaga todas as falhas.
func (q *Queue) FlushFailed() error {
	if s := q.Failed(); s != nil {
		return s.Flush()
	}
	return nil
}
