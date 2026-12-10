package benchmark_test

// Benchmark realista — rota que faz o que uma página de verdade faz:
// router + middleware + query no banco pelo ORM + template renderizado.
// Os benchmarks de router puro medem só o roteamento e não dizem nada sobre
// o custo de uma página real; é este número que serve para comparar com
// outros frameworks (Goravel, Gin+GORM etc.) na mesma máquina.
//
// Banco: SQLite em arquivo temporário (roda em qualquer máquina e no CI).
// Para medir com Postgres e rede de verdade, use os scripts de carga em
// core/router/benchmark/load/ (wrk e k6).
//
// Comparação entre commits com benchstat:
//
//	go test ./core/router/benchmark/ -run='^$' -bench=Realistic -count=10 > novo.txt
//	benchstat antigo.txt novo.txt

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"kyrux/core/database"
	"kyrux/core/orm"
	"kyrux/core/render"
	"kyrux/core/router"

	_ "modernc.org/sqlite"
)

type BenchItem struct {
	ID    int64 `kyrux:"pk"`
	Nome  string
	Preco float64
}

const realisticTemplate = `{% extends "base.html" %}
{% block "content" %}<table>{{ range .Items }}<tr><td>{{ .ID }}</td><td>{{ .Nome }}</td><td>{{ .Preco }}</td></tr>{{ end }}</table>{% endblock "content" %}`

const realisticBase = `<!DOCTYPE html><html><head><title>{{ .Title }}</title></head><body>{% block "content" %}{% endblock "content" %}</body></html>`

func setupRealistic(b *testing.B) *router.Router {
	b.Helper()
	dir := b.TempDir()
	db, err := database.Open("sqlite", filepath.Join(dir, "bench.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })

	table := orm.MetaOf[BenchItem]().Table
	if _, err := db.Exec(`CREATE TABLE ` + table + ` (id INTEGER PRIMARY KEY, nome TEXT NOT NULL DEFAULT '', preco REAL NOT NULL DEFAULT 0)`); err != nil {
		b.Fatal(err)
	}
	seed := make([]*BenchItem, 200)
	for i := range seed {
		seed[i] = &BenchItem{Nome: fmt.Sprintf("Produto %d", i), Preco: float64(i) * 1.5}
	}
	if err := orm.CreateAll(db, seed); err != nil {
		b.Fatal(err)
	}

	tplDir := filepath.Join(dir, "templates")
	os.MkdirAll(tplDir, 0o755)
	os.WriteFile(filepath.Join(tplDir, "base.html"), []byte(realisticBase), 0o644)
	os.WriteFile(filepath.Join(tplDir, "list.html"), []byte(realisticTemplate), 0o644)
	eng, err := render.New(tplDir)
	if err != nil {
		b.Fatal(err)
	}

	r := router.New()
	r.Use(func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			ctx.Set("req_id", "abc123")
			next(ctx)
		}
	})
	r.Handle("GET /produtos/", func(ctx *router.Context) {
		items, err := orm.FromDB[BenchItem](db).Ctx(ctx.Request.Context()).
			Where("preco > ?", 10).OrderBy("id").Limit(20).All()
		if err != nil {
			http.Error(ctx.Writer, err.Error(), 500)
			return
		}
		if err := eng.Render(ctx.Writer, "list.html", map[string]any{"Title": "Produtos", "Items": items}); err != nil {
			http.Error(ctx.Writer, err.Error(), 500)
		}
	})

	// sanidade: a rota tem de responder 200 com conteúdo antes de medir
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/produtos/", nil))
	if w.Code != 200 || len(w.Body.Bytes()) < 200 {
		b.Fatalf("rota realista: status %d, corpo %q", w.Code, w.Body.String())
	}
	return r
}

func BenchmarkRealisticDBTemplate(b *testing.B) {
	r := setupRealistic(b)
	req := httptest.NewRequest("GET", "/produtos/", nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}
}

func BenchmarkRealisticDBTemplateParallel(b *testing.B) {
	r := setupRealistic(b)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		req := httptest.NewRequest("GET", "/produtos/", nil)
		for pb.Next() {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
		}
	})
}
