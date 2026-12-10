package events

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPoolLimitaGoroutines(t *testing.T) {
	b := NewBusWithWorkers(4, 100)
	defer b.Close()
	var wg sync.WaitGroup
	var n atomic.Int64
	b.Subscribe("e", func(any) {
		time.Sleep(time.Millisecond)
		n.Add(1)
		wg.Done()
	})
	before := runtime.NumGoroutine()
	const total = 2000
	wg.Add(total)
	peak := 0
	for i := 0; i < total; i++ {
		b.Publish("e", i)
		if g := runtime.NumGoroutine(); g > peak {
			peak = g
		}
	}
	wg.Wait()
	if n.Load() != total {
		t.Fatalf("handlers executados: %d de %d (nenhum evento pode ser perdido)", n.Load(), total)
	}
	if peak-before > 10 {
		t.Fatalf("goroutines subiram %d acima do início; o pool deveria limitar", peak-before)
	}
}

func TestHandlerQuePublicaNaoTrava(t *testing.T) {
	b := NewBusWithWorkers(1, 0) // sem fila: tudo roda no chamador
	defer b.Close()
	done := make(chan struct{})
	b.Subscribe("a", func(any) { b.Publish("b", nil) })
	b.Subscribe("b", func(any) { close(done) })
	b.Publish("a", nil)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler que publica travou o bus")
	}
}

func TestPanicNoHandlerNaoDerruba(t *testing.T) {
	b := NewBusWithWorkers(1, 10)
	defer b.Close()
	done := make(chan struct{})
	b.Subscribe("x", func(any) { panic("boom") })
	b.Subscribe("x", func(any) { close(done) })
	b.Publish("x", nil)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker morreu após panic")
	}
}
