// Package logger configura o log da aplicação sobre log/slog.
//
// Canais (LOG_CHANNEL):
//
//	stdout  — saída padrão (padrão)
//	stderr  — erro padrão
//	single  — um arquivo só (LOG_PATH, padrão storage/logs/kyrux.log)
//	daily   — um arquivo por dia (kyrux-2026-12-10.log), apaga os mais
//	          antigos que LOG_DAYS (padrão 14)
//	stack   — vários canais ao mesmo tempo: LOG_STACK=stdout,daily
//
// LOG_LEVEL: debug, info (padrão), warn, error. LOG_FORMAT: text (padrão)
// ou json.
//
// Setup troca o logger padrão do slog — e com ele o pacote log da
// biblioteca padrão, então os log.Printf existentes também passam a ir
// para o canal configurado. No código:
//
//	slog.Info("pedido pago", "id", p.ID)
//	fw.Log.Warn("estoque baixo", "produto", id)
//	logger.From(ctx.Request.Context()).Error("falhou", "err", err)
package logger

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Config descreve um logger. Os zeros viram os padrões.
type Config struct {
	Channel string   // stdout, stderr, single, daily, stack
	Stack   []string // canais do stack
	Level   string   // debug, info, warn, error
	Format  string   // text, json
	Path    string   // arquivo (single) ou base do nome (daily)
	Days    int      // retenção do daily
}

// ParseLevel converte "debug"/"info"/"warn"/"error".
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("logger: LOG_LEVEL %q inválido (use debug, info, warn ou error)", s)
}

// New monta o logger. Feche o io.Closer ao encerrar (arquivos).
func New(cfg Config) (*slog.Logger, io.Closer, error) {
	level, err := ParseLevel(cfg.Level)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Path == "" {
		cfg.Path = filepath.Join("storage", "logs", "kyrux.log")
	}
	if cfg.Days <= 0 {
		cfg.Days = 14
	}
	ch := strings.ToLower(strings.TrimSpace(cfg.Channel))
	if ch == "" {
		ch = "stdout"
	}
	names := []string{ch}
	if ch == "stack" {
		names = cfg.Stack
		if len(names) == 0 {
			names = []string{"stdout", "daily"}
		}
	}
	var (
		writers []io.Writer
		closers multiCloser
	)
	for _, n := range names {
		w, c, err := open(strings.ToLower(strings.TrimSpace(n)), cfg)
		if err != nil {
			closers.Close()
			return nil, nil, err
		}
		writers = append(writers, w)
		if c != nil {
			closers = append(closers, c)
		}
	}
	out := io.MultiWriter(writers...)
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	switch strings.ToLower(cfg.Format) {
	case "", "text":
		h = slog.NewTextHandler(out, opts)
	case "json":
		h = slog.NewJSONHandler(out, opts)
	default:
		closers.Close()
		return nil, nil, fmt.Errorf("logger: LOG_FORMAT %q inválido (use text ou json)", cfg.Format)
	}
	return slog.New(h), closers, nil
}

func open(name string, cfg Config) (io.Writer, io.Closer, error) {
	switch name {
	case "stdout":
		return os.Stdout, nil, nil
	case "stderr":
		return os.Stderr, nil, nil
	case "single":
		if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
			return nil, nil, err
		}
		f, err := os.OpenFile(cfg.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, nil, err
		}
		return f, f, nil
	case "daily":
		d := &Daily{Path: cfg.Path, Days: cfg.Days}
		return d, d, nil
	case "stack":
		return nil, nil, errors.New("logger: stack dentro de stack")
	}
	return nil, nil, fmt.Errorf("logger: canal %q desconhecido (use stdout, stderr, single, daily ou stack)", name)
}

// Setup monta o logger e o torna o padrão de slog e de log.
func Setup(cfg Config) (*slog.Logger, io.Closer, error) {
	l, c, err := New(cfg)
	if err != nil {
		return nil, nil, err
	}
	slog.SetDefault(l)
	return l, c, nil
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var errs []error
	for _, c := range m {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

// Daily grava em <base>-AAAA-MM-DD<ext> e troca de arquivo na virada do
// dia, apagando os arquivos com mais de Days dias.
type Daily struct {
	Path string
	Days int
	Now  func() time.Time // testes

	mu   sync.Mutex
	day  string
	file *os.File
}

func (d *Daily) name(day string) string {
	ext := filepath.Ext(d.Path)
	return strings.TrimSuffix(d.Path, ext) + "-" + day + ext
}

func (d *Daily) Write(p []byte) (int, error) {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	day := now().Format("2006-01-02")
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.file == nil || d.day != day {
		if d.file != nil {
			d.file.Close()
			d.file = nil
		}
		if err := os.MkdirAll(filepath.Dir(d.Path), 0o755); err != nil {
			return 0, err
		}
		f, err := os.OpenFile(d.name(day), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, err
		}
		d.file, d.day = f, day
		d.prune(now())
	}
	return d.file.Write(p)
}

func (d *Daily) prune(now time.Time) {
	if d.Days <= 0 {
		return
	}
	ext := filepath.Ext(d.Path)
	base := strings.TrimSuffix(filepath.Base(d.Path), ext) + "-"
	limit := now.AddDate(0, 0, -d.Days).Format("2006-01-02")
	entries, _ := os.ReadDir(filepath.Dir(d.Path))
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, base) || !strings.HasSuffix(n, ext) {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(n, base), ext)
		if _, err := time.Parse("2006-01-02", day); err == nil && day < limit {
			os.Remove(filepath.Join(filepath.Dir(d.Path), n))
		}
	}
}

func (d *Daily) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.file == nil {
		return nil
	}
	err := d.file.Close()
	d.file = nil
	return err
}

type ctxKey struct{}

// WithContext guarda l no context (ex.: com o id da requisição).
func WithContext(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// From devolve o logger guardado no context, ou o padrão.
func From(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok {
			return l
		}
	}
	return slog.Default()
}
