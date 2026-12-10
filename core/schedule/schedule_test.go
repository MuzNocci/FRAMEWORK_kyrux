package schedule

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestCronNext(t *testing.T) {
	loc := time.UTC
	base := time.Date(2026, 12, 10, 10, 7, 30, 0, loc) // quinta-feira
	cases := []struct{ expr, want string }{
		{"*/15 * * * *", "2026-12-10 10:15"},
		{"0 3 * * *", "2026-12-11 03:00"},
		{"30 9 * * 1-5", "2026-12-11 09:30"},
		{"0 0 1 * *", "2027-01-01 00:00"},
		{"0 12 * * 0", "2026-12-13 12:00"},
		{"0 12 * * 7", "2026-12-13 12:00"},
		{"0 0 29 2 *", "2028-02-29 00:00"},
		{"@hourly", "2026-12-10 11:00"},
		{"0 8-18/5 * * *", "2026-12-10 13:00"},
		{"0 0 15 * 5", "2026-12-11 00:00"}, // dia 15 OU sexta
	}
	for _, c := range cases {
		got := MustCron(c.expr).Next(base).Format("2006-01-02 15:04")
		if got != c.want {
			t.Errorf("%s: próximo = %s, quer %s", c.expr, got, c.want)
		}
	}
	for _, bad := range []string{"* * *", "60 * * * *", "* 25 * * *", "*/0 * * * *", "a * * * *"} {
		if _, err := ParseCron(bad); err == nil {
			t.Errorf("%q deveria ser inválida", bad)
		}
	}
}

func TestEveryEWithoutOverlapping(t *testing.T) {
	s := New(nil)
	var rapidas, lentas atomic.Int32
	s.Every("rapida", 20*time.Millisecond, func(context.Context) error { rapidas.Add(1); return nil })
	s.Every("lenta", 10*time.Millisecond, func(ctx context.Context) error {
		lentas.Add(1)
		select {
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
		}
		return nil
	}).WithoutOverlapping()
	s.Every("panica", 15*time.Millisecond, func(context.Context) error { panic("boom") })
	s.Start()
	time.Sleep(200 * time.Millisecond)
	s.Stop()
	if n := rapidas.Load(); n < 5 {
		t.Errorf("rápida rodou %d vezes", n)
	}
	if n := lentas.Load(); n != 1 {
		t.Errorf("lenta sobreposta: rodou %d vezes", n)
	}
	infos := s.Tasks()
	if len(infos) != 3 {
		t.Fatalf("Tasks = %d", len(infos))
	}
	for _, i := range infos {
		if i.Name == "panica" && i.LastErr == nil {
			t.Error("panic deveria virar LastErr")
		}
	}
}

func TestOnOneServerComRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	var total atomic.Int32
	var ss []*Scheduler
	for i := 0; i < 3; i++ { // 3 réplicas
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { rdb.Close() })
		s := New(nil)
		s.SetLocker(NewRedisLocker(rdb))
		fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return fixed } // mesmo "horário" nas 3
		s.add(&Task{name: "unica", fn: func(context.Context) error { total.Add(1); return nil }, every: time.Hour, oneSrv: true})
		ss = append(ss, s)
	}
	for _, s := range ss {
		s.mu.Lock()
		task := s.tasks[0]
		s.mu.Unlock()
		s.run(task, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	for _, s := range ss {
		s.wg.Wait() // espera as execuções disparadas por run
		s.Stop()
	}
	if n := total.Load(); n != 1 {
		t.Fatalf("OnOneServer rodou %d vezes, quer 1", n)
	}
}

func TestDailyAtERunNow(t *testing.T) {
	s := New(time.UTC)
	var ran atomic.Bool
	s.DailyAt("rel", "03:30", func(context.Context) error { ran.Store(true); return nil })
	if s.Tasks()[0].Next.Format("15:04") != "03:30" {
		t.Fatalf("DailyAt next = %v", s.Tasks()[0].Next)
	}
	if err := s.RunNow(context.Background(), "rel"); err != nil || !ran.Load() {
		t.Fatal("RunNow")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("nome duplicado deveria dar panic")
		}
	}()
	s.Daily("rel", func(context.Context) error { return nil })
}
