package task

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestAllRodaEmParalelo(t *testing.T) {
	start := time.Now()
	err := All(context.Background(),
		func(context.Context) error { time.Sleep(50 * time.Millisecond); return nil },
		func(context.Context) error { time.Sleep(50 * time.Millisecond); return nil },
		func(context.Context) error { time.Sleep(50 * time.Millisecond); return nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 120*time.Millisecond {
		t.Fatalf("esperava ~50ms (paralelo), levou %v", d)
	}
}

func TestAllPrimeiroErroCancelaAsOutras(t *testing.T) {
	boom := errors.New("boom")
	var cancelada atomic.Bool
	err := All(context.Background(),
		func(context.Context) error { return boom },
		func(c context.Context) error {
			select {
			case <-c.Done():
				cancelada.Store(true)
			case <-time.After(time.Second):
			}
			return nil
		},
	)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, quer boom", err)
	}
	if !cancelada.Load() {
		t.Fatal("o context da outra tarefa devia ter sido cancelado")
	}
}

func TestAllPanicViraErro(t *testing.T) {
	err := All(context.Background(),
		func(context.Context) error { panic("explodiu") },
		func(context.Context) error { return nil },
	)
	var pe *PanicError
	if !errors.As(err, &pe) || pe.Value != "explodiu" || len(pe.Stack) == 0 {
		t.Fatalf("esperava *PanicError com stack, veio %#v", err)
	}
	// uma função só, sem goroutine: panic também vira erro
	if err := All(context.Background(), func(context.Context) error { panic(1) }); !errors.As(err, &pe) {
		t.Fatalf("esperava *PanicError, veio %v", err)
	}
}

func TestBothEThree(t *testing.T) {
	a, b, err := Both(context.Background(),
		func(context.Context) (int, error) { return 7, nil },
		func(context.Context) (string, error) { return "x", nil },
	)
	if err != nil || a != 7 || b != "x" {
		t.Fatalf("Both = %v %q %v", a, b, err)
	}
	x, y, z, err := Three(context.Background(),
		func(context.Context) (int, error) { return 1, nil },
		func(context.Context) (bool, error) { return true, nil },
		func(context.Context) ([]int, error) { return []int{3}, nil },
	)
	if err != nil || x != 1 || !y || len(z) != 1 {
		t.Fatalf("Three = %v %v %v %v", x, y, z, err)
	}
}

func TestMapMantemOrdemERespeitaLimite(t *testing.T) {
	var ativos, pico atomic.Int32
	items := []int{1, 2, 3, 4, 5, 6, 7, 8}
	out, err := Map(context.Background(), items, 3, func(_ context.Context, n int) (int, error) {
		cur := ativos.Add(1)
		for {
			p := pico.Load()
			if cur <= p || pico.CompareAndSwap(p, cur) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		ativos.Add(-1)
		return n * n, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range items {
		if out[i] != n*n {
			t.Fatalf("out[%d] = %d, quer %d", i, out[i], n*n)
		}
	}
	if pico.Load() > 3 {
		t.Fatalf("limite 3 desrespeitado: pico %d", pico.Load())
	}
}

func TestMapErro(t *testing.T) {
	boom := errors.New("boom")
	_, err := Map(context.Background(), []int{1, 2, 3}, 0, func(_ context.Context, n int) (int, error) {
		if n == 2 {
			return 0, boom
		}
		return n, nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func BenchmarkAllDuas(b *testing.B) {
	ctx := context.Background()
	f := func(context.Context) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		_ = All(ctx, f, f)
	}
}
