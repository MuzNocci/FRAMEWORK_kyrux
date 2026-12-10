package render

import (
	"compress/gzip"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withApps(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := AppsDir
	AppsDir = filepath.Join(dir, "apps")
	t.Cleanup(func() { AppsDir = old })
	p := filepath.Join(AppsDir, "blog", "statics", "styles")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	css := strings.Repeat("body{color:red}\n", 200)
	if err := os.WriteFile(filepath.Join(p, "site.css"), []byte(css), 0o644); err != nil {
		t.Fatal(err)
	}
	return AppsDir
}

func TestStaticsAcrescentaVersao(t *testing.T) {
	apps := withApps(t)
	u := staticURL("blog", "styles/site.css")
	if !strings.HasPrefix(u, "/statics/blog/styles/site.css?v=") || len(u) != len("/statics/blog/styles/site.css?v=")+10 {
		t.Fatalf("url sem versão: %q", u)
	}
	// Conteúdo novo, versão nova.
	os.WriteFile(filepath.Join(apps, "blog", "statics", "styles", "site.css"), []byte("body{}"), 0o644)
	staticVersions.Clear()
	if u2 := staticURL("blog", "styles/site.css"); u2 == u {
		t.Fatal("mudar o arquivo deveria mudar a versão")
	}
	if u3 := staticURL("blog", "nao-existe.css"); strings.Contains(u3, "?v=") {
		t.Fatal("arquivo inexistente não leva versão")
	}
}

func TestEstaticoServidoComGzip(t *testing.T) {
	apps := withApps(t)
	SetDebug(false)
	h := MultiStaticHandler(apps)
	req := httptest.NewRequest("GET", "/blog/styles/site.css?v=abc", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("esperava gzip, headers: %v", rec.Header())
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatal("com ?v= o cache deveria ser immutable")
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if !strings.HasPrefix(string(body), "body{color:red}") {
		t.Fatalf("conteúdo descomprimido errado: %q", body[:20])
	}

	// Sem Accept-Encoding: original.
	req2 := httptest.NewRequest("GET", "/blog/styles/site.css", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Header().Get("Content-Encoding") != "" || !strings.HasPrefix(rec2.Body.String(), "body{") {
		t.Fatal("sem gzip aceito, deveria servir o original")
	}
}
