package logger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSingleJSONENivel(t *testing.T) {
	p := filepath.Join(t.TempDir(), "logs", "app.log")
	l, c, err := New(Config{Channel: "single", Path: p, Format: "json", Level: "warn"})
	if err != nil {
		t.Fatal(err)
	}
	l.Info("não aparece")
	l.Warn("aparece", "id", 7)
	c.Close()
	b, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 1 {
		t.Fatalf("linhas: %q", b)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil || m["msg"] != "aparece" || m["id"] != float64(7) {
		t.Fatalf("%v %v", m, err)
	}
}

func TestDailyRotacionaEApaga(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "kyrux.log")
	old := filepath.Join(dir, "kyrux-2020-01-01.log")
	os.WriteFile(old, []byte("velho\n"), 0o644)
	now := time.Date(2026, 12, 10, 23, 59, 0, 0, time.UTC)
	d := &Daily{Path: p, Days: 7, Now: func() time.Time { return now }}
	d.Write([]byte("a\n"))
	now = now.Add(2 * time.Minute)
	d.Write([]byte("b\n"))
	d.Close()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("arquivo antigo não foi apagado")
	}
	for day, want := range map[string]string{"2026-12-10": "a\n", "2026-12-11": "b\n"} {
		b, _ := os.ReadFile(filepath.Join(dir, "kyrux-"+day+".log"))
		if string(b) != want {
			t.Fatalf("%s: %q", day, b)
		}
	}
}

func TestConfigInvalida(t *testing.T) {
	for _, c := range []Config{{Level: "x"}, {Format: "xml"}, {Channel: "papel"}, {Channel: "stack", Stack: []string{"stack"}}} {
		if _, _, err := New(c); err == nil {
			t.Errorf("%+v: sem erro", c)
		}
	}
}
