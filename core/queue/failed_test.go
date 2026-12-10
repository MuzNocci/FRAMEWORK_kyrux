package queue

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("tempo esgotado")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestChainEmOrdem(t *testing.T) {
	q := New(2, 0)
	defer q.Close()
	var mu sync.Mutex
	var got []string
	for _, n := range []string{"a", "b", "c"} {
		q.Register(n, func(p any) error {
			mu.Lock()
			got = append(got, n+p.(string))
			mu.Unlock()
			return nil
		})
	}
	if err := q.Chain(Job{"a", "1"}, Job{"b", "2"}, Job{"c", "3"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 3 })
	if got[0] != "a1" || got[1] != "b2" || got[2] != "c3" {
		t.Fatalf("%v", got)
	}
	if err := q.Chain(Job{"a", 1}, Job{"x", 2}); !errors.Is(err, ErrNoHandler) {
		t.Fatalf("handler ausente: %v", err)
	}
}

func TestFalhaVaiProRegistroERetryContinuaChain(t *testing.T) {
	q := New(1, 0)
	defer q.Close()
	q.SetMaxRetries(1)
	var mu sync.Mutex
	falhar := true
	var depois []any
	q.Register("pagar", func(p any) error {
		mu.Lock()
		defer mu.Unlock()
		if falhar {
			panic("gateway fora")
		}
		return nil
	})
	q.Register("avisar", func(p any) error {
		mu.Lock()
		depois = append(depois, p)
		mu.Unlock()
		return nil
	})
	q.Chain(Job{"pagar", 10}, Job{"avisar", "ok"})
	var fj []FailedJob
	waitFor(t, func() bool { fj, _ = q.Failed().All(); return len(fj) == 1 })
	if fj[0].Name != "pagar" || fj[0].Error != "panic: gateway fora" || len(fj[0].Chain) != 1 || fj[0].Attempts != 1 {
		t.Fatalf("%+v", fj[0])
	}
	mu.Lock()
	falhar = false
	if len(depois) != 0 {
		t.Fatal("encadeamento rodou depois da falha")
	}
	mu.Unlock()
	if err := q.Retry(fj[0].ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(depois) == 1 })
	if all, _ := q.Failed().All(); len(all) != 0 {
		t.Fatalf("registro não esvaziou: %v", all)
	}
	if err := q.Retry("nada"); !errors.Is(err, ErrFailedNotFound) {
		t.Fatal(err)
	}
}

func TestForgetFlushEMax(t *testing.T) {
	s := &MemoryFailedStore{Max: 2}
	q := &Queue{failed: s}
	for _, n := range []string{"a", "b", "c"} {
		s.Add(FailedJob{ID: n, Name: n})
	}
	all, _ := s.All()
	if len(all) != 2 || all[0].ID != "b" {
		t.Fatalf("%v", all)
	}
	if err := q.Forget("b"); err != nil {
		t.Fatal(err)
	}
	if err := q.Forget("b"); !errors.Is(err, ErrFailedNotFound) {
		t.Fatal(err)
	}
	q.FlushFailed()
	if all, _ := s.All(); len(all) != 0 {
		t.Fatal(all)
	}
}

func TestRedisFalhaERetryPeloProdutor(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	q, err := NewRedis(mr.Addr(), "", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	q.SetMaxRetries(1)
	var mu sync.Mutex
	falhar, feitos := true, 0
	q.Register("job", func(p any) error {
		mu.Lock()
		defer mu.Unlock()
		if falhar {
			return errors.New("ruim")
		}
		feitos++
		return nil
	})
	q.Chain(Job{"job", map[string]any{"id": 1}}, Job{"job", 2})

	prod, err := NewRedisProducer(mr.Addr(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	var fj []FailedJob
	waitFor(t, func() bool { fj, _ = prod.Failed().All(); return len(fj) == 1 })
	if fj[0].Error != "ruim" || len(fj[0].Chain) != 1 {
		t.Fatalf("%+v", fj[0])
	}
	mu.Lock()
	falhar = false
	mu.Unlock()
	if n, err := prod.RetryAll(); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return feitos == 2 })
}
