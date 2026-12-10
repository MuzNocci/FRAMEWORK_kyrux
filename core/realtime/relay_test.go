package realtime

import (
	"testing"
	"time"

	"kyrux/core/events"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRelayRedisEntregaEmOutraReplica(t *testing.T) {
	mr := miniredis.RunT(t)
	rdbA := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rdbB := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdbA.Close()
	defer rdbB.Close()

	a, b := NewHub(events.NewBus()), NewHub(events.NewBus())
	if err := a.EnableRedis(rdbA, ""); err != nil {
		t.Fatal(err)
	}
	if err := b.EnableRedis(rdbB, ""); err != nil {
		t.Fatal(err)
	}
	defer a.DisableRedis()
	defer b.DisableRedis()

	// Cliente conectado só na réplica B.
	cb := &Client{id: "c1", key: "sess-1", hub: b, send: make(chan []byte, 4)}
	b.mu.Lock()
	b.clients[cb.id] = cb
	b.mu.Unlock()
	// Cliente na réplica A, para conferir que não recebe em dobro.
	ca := &Client{id: "c2", key: "sess-1", hub: a, send: make(chan []byte, 4)}
	a.mu.Lock()
	a.clients[ca.id] = ca
	a.mu.Unlock()

	a.ReplaceFor("sess-1", "saldo", "<b>10</b>")

	select {
	case <-cb.send:
	case <-time.After(2 * time.Second):
		t.Fatal("a atualização publicada na réplica A não chegou ao cliente da réplica B")
	}
	select {
	case <-ca.send:
	default:
		t.Fatal("o cliente local da réplica A deveria receber")
	}
	select {
	case <-ca.send:
		t.Fatal("o cliente local não pode receber em dobro (eco do Redis)")
	case <-time.After(200 * time.Millisecond):
	}
}
