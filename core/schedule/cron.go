package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron é uma expressão de 5 campos: minuto hora dia-do-mês mês dia-da-semana.
// Aceita *, listas (1,15), intervalos (1-5), passos (*/10, 8-18/2) e os
// atalhos @hourly, @daily, @weekly, @monthly e @yearly. Dia da semana: 0 ou
// 7 = domingo. Como no cron tradicional, se dia-do-mês e dia-da-semana forem
// ambos restritos, basta um deles bater.
type Cron struct {
	minute, hour, dom, month, dow uint64 // bitsets
	domStar, dowStar              bool
	expr                          string
}

var cronAliases = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
}

// ParseCron interpreta uma expressão cron.
func ParseCron(expr string) (*Cron, error) {
	src := strings.TrimSpace(expr)
	if a, ok := cronAliases[src]; ok {
		src = a
	}
	f := strings.Fields(src)
	if len(f) != 5 {
		return nil, fmt.Errorf("schedule: cron %q: esperados 5 campos, vieram %d", expr, len(f))
	}
	c := &Cron{expr: expr, domStar: f[2] == "*", dowStar: f[4] == "*"}
	var err error
	if c.minute, err = parseField(f[0], 0, 59); err != nil {
		return nil, fmt.Errorf("schedule: cron %q: minuto: %w", expr, err)
	}
	if c.hour, err = parseField(f[1], 0, 23); err != nil {
		return nil, fmt.Errorf("schedule: cron %q: hora: %w", expr, err)
	}
	if c.dom, err = parseField(f[2], 1, 31); err != nil {
		return nil, fmt.Errorf("schedule: cron %q: dia do mês: %w", expr, err)
	}
	if c.month, err = parseField(f[3], 1, 12); err != nil {
		return nil, fmt.Errorf("schedule: cron %q: mês: %w", expr, err)
	}
	if c.dow, err = parseField(f[4], 0, 7); err != nil {
		return nil, fmt.Errorf("schedule: cron %q: dia da semana: %w", expr, err)
	}
	if c.dow&(1<<7) != 0 { // 7 = domingo
		c.dow |= 1
	}
	return c, nil
}

// MustCron é ParseCron que entra em pânico com expressão inválida.
func MustCron(expr string) *Cron {
	c, err := ParseCron(expr)
	if err != nil {
		panic(err)
	}
	return c
}

func (c *Cron) String() string { return c.expr }

func parseField(s string, lo, hi int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(s, ",") {
		rng, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return 0, fmt.Errorf("passo inválido %q", part)
			}
			step = n
		}
		var start, end int
		switch {
		case rng == "*":
			start, end = lo, hi
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			x, e1 := strconv.Atoi(a)
			y, e2 := strconv.Atoi(b)
			if e1 != nil || e2 != nil {
				return 0, fmt.Errorf("intervalo inválido %q", part)
			}
			start, end = x, y
		default:
			x, err := strconv.Atoi(rng)
			if err != nil {
				return 0, fmt.Errorf("valor inválido %q", part)
			}
			start, end = x, x
			if hasStep {
				end = hi
			}
		}
		if start < lo || end > hi || start > end {
			return 0, fmt.Errorf("fora do intervalo %d-%d: %q", lo, hi, part)
		}
		for i := start; i <= end; i += step {
			bits |= 1 << uint(i)
		}
	}
	return bits, nil
}

func (c *Cron) dayMatches(t time.Time) bool {
	dom := c.dom&(1<<uint(t.Day())) != 0
	dow := c.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return dow
	case c.dowStar:
		return dom
	}
	return dom || dow
}

// Next devolve o próximo instante (minuto cheio) depois de t que bate com a
// expressão, no fuso de t. Zero se não houver em 5 anos.
func (c *Cron) Next(t time.Time) time.Time {
	t = t.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if c.month&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if c.hour&(1<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if c.minute&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}
