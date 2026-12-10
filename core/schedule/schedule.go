// Package schedule roda tarefas periódicas dentro da aplicação — o
// equivalente ao "schedule" do Laravel, sem precisar de crontab no servidor.
//
//	fw.Schedule.Cron("limpar-sessoes", "*/15 * * * *", limparSessoes)
//	fw.Schedule.DailyAt("relatorio", "03:00", gerarRelatorio).WithoutOverlapping()
//	fw.Schedule.Every("ping", 30*time.Second, pingar).OnOneServer()
//
// Cada tarefa recebe um context cancelado no shutdown do servidor. Erros e
// panics vão para o log e não param o agendador.
//
// Várias réplicas: sem OnOneServer, cada réplica roda a tarefa. Com ele, só
// a que conseguir a trava (Redis, ver SetLocker) roda naquele horário.
package schedule

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Func é o trabalho de uma tarefa.
type Func func(ctx context.Context) error

// Locker dá exclusão entre réplicas para OnOneServer. TryLock devolve true
// se a trava key foi obtida por ttl.
type Locker interface {
	TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error)
}

// Task é uma tarefa agendada. Configure com os métodos encadeáveis.
type Task struct {
	name    string
	fn      Func
	cron    *Cron
	every   time.Duration
	noOver  bool
	oneSrv  bool
	timeout time.Duration
	running atomic.Bool
	next    time.Time
	lastRun time.Time
	lastErr error
	mu      sync.Mutex
}

// WithoutOverlapping pula uma execução se a anterior ainda estiver rodando.
func (t *Task) WithoutOverlapping() *Task { t.noOver = true; return t }

// OnOneServer faz só uma réplica rodar a tarefa em cada horário (exige
// Locker — sem ele, roda em todas e avisa no log).
func (t *Task) OnOneServer() *Task { t.oneSrv = true; return t }

// Timeout cancela o context da tarefa depois de d.
func (t *Task) Timeout(d time.Duration) *Task { t.timeout = d; return t }

// Info é o estado de uma tarefa, para listagem.
type Info struct {
	Name    string
	Spec    string
	Next    time.Time
	LastRun time.Time
	LastErr error
	Running bool
}

// Scheduler executa as tarefas registradas.
type Scheduler struct {
	mu      sync.Mutex
	tasks   []*Task
	loc     *time.Location
	locker  Locker
	wake    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool
	now     func() time.Time
}

// New cria um agendador no fuso loc (nil = UTC). Horários de DailyAt e das
// expressões cron são interpretados nesse fuso.
func New(loc *time.Location) *Scheduler {
	if loc == nil {
		loc = time.UTC
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{loc: loc, wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel, now: time.Now}
}

// SetLocker define a trava usada por OnOneServer.
func (s *Scheduler) SetLocker(l Locker) {
	s.mu.Lock()
	s.locker = l
	s.mu.Unlock()
}

func (s *Scheduler) add(t *Task) *Task {
	s.mu.Lock()
	for _, other := range s.tasks {
		if other.name == t.name {
			s.mu.Unlock()
			panic(fmt.Sprintf("schedule: tarefa %q registrada duas vezes", t.name))
		}
	}
	t.next = s.nextRun(t, s.now())
	s.tasks = append(s.tasks, t)
	s.mu.Unlock()
	s.poke()
	return t
}

// Cron agenda fn pela expressão cron (ver Cron). Panic se a expressão for inválida.
func (s *Scheduler) Cron(name, expr string, fn Func) *Task {
	return s.add(&Task{name: name, fn: fn, cron: MustCron(expr)})
}

// Every agenda fn a cada d (a primeira execução é d depois do início).
func (s *Scheduler) Every(name string, d time.Duration, fn Func) *Task {
	if d <= 0 {
		panic("schedule: Every exige intervalo positivo")
	}
	return s.add(&Task{name: name, fn: fn, every: d})
}

// EveryMinute, Hourly, Daily, Weekly e Monthly são atalhos de Cron.
func (s *Scheduler) EveryMinute(name string, fn Func) *Task { return s.Cron(name, "* * * * *", fn) }
func (s *Scheduler) Hourly(name string, fn Func) *Task      { return s.Cron(name, "@hourly", fn) }
func (s *Scheduler) Daily(name string, fn Func) *Task       { return s.Cron(name, "@daily", fn) }
func (s *Scheduler) Weekly(name string, fn Func) *Task      { return s.Cron(name, "@weekly", fn) }
func (s *Scheduler) Monthly(name string, fn Func) *Task     { return s.Cron(name, "@monthly", fn) }

// DailyAt agenda fn todo dia no horário "HH:MM".
func (s *Scheduler) DailyAt(name, hhmm string, fn Func) *Task {
	h, m, ok := parseHHMM(hhmm)
	if !ok {
		panic(fmt.Sprintf("schedule: horário inválido %q (use HH:MM)", hhmm))
	}
	return s.Cron(name, fmt.Sprintf("%d %d * * *", m, h), fn)
}

func parseHHMM(s string) (int, int, bool) {
	a, b, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, false
	}
	h, e1 := strconv.Atoi(a)
	m, e2 := strconv.Atoi(b)
	return h, m, e1 == nil && e2 == nil && h >= 0 && h < 24 && m >= 0 && m < 60
}

func (s *Scheduler) nextRun(t *Task, from time.Time) time.Time {
	if t.cron != nil {
		return t.cron.Next(from.In(s.loc))
	}
	return from.Add(t.every)
}

// Tasks lista as tarefas e o próximo horário de cada uma.
func (s *Scheduler) Tasks() []Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Info, 0, len(s.tasks))
	for _, t := range s.tasks {
		spec := ""
		if t.cron != nil {
			spec = t.cron.String()
		} else {
			spec = "every " + t.every.String()
		}
		t.mu.Lock()
		out = append(out, Info{Name: t.name, Spec: spec, Next: t.next, LastRun: t.lastRun, LastErr: t.lastErr, Running: t.running.Load()})
		t.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Next.Before(out[j].Next) })
	return out
}

func (s *Scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Start inicia o laço do agendador em background. Idempotente.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	s.wg.Add(1)
	go s.loop()
}

// Stop cancela o context das tarefas e espera as que estão rodando terminarem.
func (s *Scheduler) Stop() {
	s.cancel()
	s.wg.Wait()
}

func (s *Scheduler) loop() {
	defer s.wg.Done()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		now := s.now()
		var due []*Task
		earliest := now.Add(time.Hour)
		s.mu.Lock()
		for _, t := range s.tasks {
			if t.next.IsZero() {
				continue
			}
			if !t.next.After(now) {
				due = append(due, t)
				t.next = s.nextRun(t, now)
			}
			if !t.next.IsZero() && t.next.Before(earliest) {
				earliest = t.next
			}
		}
		s.mu.Unlock()
		for _, t := range due {
			s.run(t, now)
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(time.Until(earliest))
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-timer.C:
		}
	}
}

func (s *Scheduler) run(t *Task, slot time.Time) {
	if t.noOver && !t.running.CompareAndSwap(false, true) {
		log.Printf("schedule: %q ainda rodando — execução de %s pulada", t.name, slot.Format(time.DateTime))
		return
	}
	if !t.noOver {
		t.running.Store(true)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer t.running.Store(false)
		ctx := s.ctx
		if t.timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, t.timeout)
			defer cancel()
		}
		if t.oneSrv {
			s.mu.Lock()
			l := s.locker
			s.mu.Unlock()
			if l == nil {
				log.Printf("schedule: %q usa OnOneServer mas não há Locker (Redis) — rodando nesta réplica", t.name)
			} else {
				key := "kyrux:schedule:" + t.name + ":" + slot.Truncate(time.Second).UTC().Format(time.RFC3339)
				ok, err := l.TryLock(ctx, key, 10*time.Minute)
				if err != nil {
					log.Printf("schedule: %q: trava: %v — execução pulada", t.name, err)
					return
				}
				if !ok {
					return // outra réplica pegou este horário
				}
			}
		}
		err := safeCall(ctx, t)
		t.mu.Lock()
		t.lastRun, t.lastErr = slot, err
		t.mu.Unlock()
		if err != nil {
			log.Printf("schedule: %q falhou: %v", t.name, err)
		}
	}()
}

func safeCall(ctx context.Context, t *Task) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return t.fn(ctx)
}

// RunNow executa a tarefa name imediatamente (síncrono), fora do horário.
func (s *Scheduler) RunNow(ctx context.Context, name string) error {
	s.mu.Lock()
	var task *Task
	for _, t := range s.tasks {
		if t.name == name {
			task = t
		}
	}
	s.mu.Unlock()
	if task == nil {
		return fmt.Errorf("schedule: tarefa %q não existe", name)
	}
	return safeCall(ctx, task)
}
