package database

import (
	"context"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kyrux/core/environment"
)

// Observabilidade das queries feitas pelo ORM:
//
//   - DB_QUERY_TIMEOUT (ex: "30s", "500ms" ou segundos "30"): prazo padrão de
//     cada query que não tenha prazo próprio no context. Vazio ou 0 = sem prazo.
//   - DB_SLOW_QUERY_MS: queries mais lentas que isso vão para o log (só o SQL,
//     nunca os argumentos, que podem ter dados pessoais). Vazio ou 0 = desligado.
//   - Em development (SetQueryRecording(true), feito pelo bootstrap) as
//     últimas queries ficam num buffer circular, mostrado no Debug Dashboard
//     junto com a detecção de N+1 (a mesma query repetida muitas vezes na
//     mesma requisição).

var (
	queryTimeout  atomic.Int64 // nanossegundos
	slowThreshold atomic.Int64 // nanossegundos
	recording     atomic.Bool
	configOnce    sync.Once
)

func loadObserveConfig() {
	if d := parseDuration(environment.Get("DB_QUERY_TIMEOUT"), time.Second); d > 0 {
		queryTimeout.Store(int64(d))
	}
	if d := parseDuration(environment.Get("DB_SLOW_QUERY_MS"), time.Millisecond); d > 0 {
		slowThreshold.Store(int64(d))
	}
}

// parseDuration aceita "30s"/"500ms" ou um número puro na unidade informada.
func parseDuration(s string, unit time.Duration) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n <= 0 {
			return 0
		}
		return time.Duration(n) * unit
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// SetQueryTimeout define o prazo padrão por query (0 desliga). Sobrepõe
// DB_QUERY_TIMEOUT.
func SetQueryTimeout(d time.Duration) {
	configOnce.Do(loadObserveConfig)
	queryTimeout.Store(int64(d))
}

// SetSlowQueryThreshold define a partir de quanto tempo uma query vai para o
// log (0 desliga). Sobrepõe DB_SLOW_QUERY_MS.
func SetSlowQueryThreshold(d time.Duration) {
	configOnce.Do(loadObserveConfig)
	slowThreshold.Store(int64(d))
}

// SetQueryRecording liga o registro das últimas queries (Debug Dashboard).
func SetQueryRecording(on bool) { recording.Store(on) }

// QueryContext devolve o context a usar numa query: ctx (ou Background) com
// o prazo padrão aplicado quando ctx ainda não tem prazo. Chame cancel ao
// terminar de usar o resultado.
func QueryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	configOnce.Do(loadObserveConfig)
	if ctx == nil {
		ctx = context.Background()
	}
	d := time.Duration(queryTimeout.Load())
	if d <= 0 {
		return ctx, func() {}
	}
	if _, has := ctx.Deadline(); has {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// ── registro por requisição (N+1) ─────────────────────────────────────────────

type requestKey struct{}

// RequestTrace agrupa as queries de uma requisição para detectar N+1.
type RequestTrace struct {
	Method string
	Path   string
	mu     sync.Mutex
	counts map[string]int
	total  int
}

// WithRequestTrace devolve um context que registra as queries feitas com ele
// (via orm ...Ctx(ctx.Request.Context())). Usado pelo middleware de debug.
func WithRequestTrace(ctx context.Context, method, path string) (context.Context, *RequestTrace) {
	t := &RequestTrace{Method: method, Path: path, counts: map[string]int{}}
	return context.WithValue(ctx, requestKey{}, t), t
}

// n1Threshold: a mesma query repetida a partir disso numa requisição é
// apontada como provável N+1.
const n1Threshold = 5

// Finish fecha o registro da requisição: se alguma query se repetiu
// n1Threshold vezes ou mais, vira um alerta no Debug Dashboard e no log.
func (t *RequestTrace) Finish() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for q, n := range t.counts {
		if n >= n1Threshold {
			a := N1Alert{Method: t.Method, Path: t.Path, SQL: q, Count: n, At: time.Now()}
			log.Printf("kyrux: possível N+1 em %s %s: query repetida %d vezes: %s", t.Method, t.Path, n, q)
			rec.addAlert(a)
		}
	}
}

func (t *RequestTrace) add(sql string) {
	t.mu.Lock()
	t.counts[sql]++
	t.total++
	t.mu.Unlock()
}

// ── buffer das últimas queries ───────────────────────────────────────────────

// QueryRecord é uma query registrada para o Debug Dashboard.
type QueryRecord struct {
	SQL      string
	Duration time.Duration
	Err      string
	At       time.Time
}

// N1Alert é uma suspeita de N+1: a mesma query repetida numa requisição.
type N1Alert struct {
	Method string
	Path   string
	SQL    string
	Count  int
	At     time.Time
}

const (
	recentSize = 200
	alertsSize = 50
)

type recorder struct {
	mu     sync.Mutex
	recent []QueryRecord
	next   int
	alerts []N1Alert
}

var rec = &recorder{}

func (r *recorder) add(q QueryRecord) {
	r.mu.Lock()
	if len(r.recent) < recentSize {
		r.recent = append(r.recent, q)
	} else {
		r.recent[r.next] = q
	}
	r.next = (r.next + 1) % recentSize
	r.mu.Unlock()
}

func (r *recorder) addAlert(a N1Alert) {
	r.mu.Lock()
	r.alerts = append(r.alerts, a)
	if len(r.alerts) > alertsSize {
		r.alerts = r.alerts[len(r.alerts)-alertsSize:]
	}
	r.mu.Unlock()
}

// RecentQueries devolve as últimas queries registradas, da mais nova para a
// mais antiga (vazio fora de development).
func RecentQueries() []QueryRecord {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]QueryRecord, 0, len(rec.recent))
	for i := 0; i < len(rec.recent); i++ {
		idx := (rec.next - 1 - i + len(rec.recent)) % len(rec.recent)
		out = append(out, rec.recent[idx])
	}
	return out
}

// N1Alerts devolve as suspeitas de N+1, da mais nova para a mais antiga.
func N1Alerts() []N1Alert {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]N1Alert, len(rec.alerts))
	for i, a := range rec.alerts {
		out[len(rec.alerts)-1-i] = a
	}
	return out
}

// SlowestQueries devolve as n queries mais lentas do buffer.
func SlowestQueries(n int) []QueryRecord {
	all := RecentQueries()
	sort.Slice(all, func(i, j int) bool { return all[i].Duration > all[j].Duration })
	if len(all) > n {
		all = all[:n]
	}
	return all
}

// Observe registra uma query executada: log de query lenta, buffer do Debug
// Dashboard e contagem por requisição (N+1). Chamado pelo ORM.
func Observe(ctx context.Context, sql string, d time.Duration, err error) {
	configOnce.Do(loadObserveConfig)
	if th := time.Duration(slowThreshold.Load()); th > 0 && d >= th {
		log.Printf("kyrux: query lenta (%s): %s", d.Round(time.Millisecond), sql)
	}
	if ctx != nil {
		if t, ok := ctx.Value(requestKey{}).(*RequestTrace); ok {
			t.add(sql)
		}
	}
	if !recording.Load() {
		return
	}
	r := QueryRecord{SQL: sql, Duration: d, At: time.Now()}
	if err != nil {
		r.Err = err.Error()
	}
	rec.add(r)
}
