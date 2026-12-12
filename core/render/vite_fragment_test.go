package render

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kyrux/core/router"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func withAppsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := AppsDir
	AppsDir = dir
	t.Cleanup(func() {
		AppsDir = old
		SetDebug(false)
		viteManifests.Range(func(k, _ any) bool { viteManifests.Delete(k); return true })
	})
	return dir
}

const manifest = `{
  "src/app.tsx": {"file": "assets/app-abc123.js", "src": "src/app.tsx", "isEntry": true,
                  "imports": ["_vendor-x1.js"], "css": ["assets/app-def456.css"]},
  "_vendor-x1.js": {"file": "assets/vendor-x1.js", "css": ["assets/vendor-y2.css"]},
  "src/extra.css": {"file": "assets/extra-9.css", "src": "src/extra.css", "isEntry": true}
}`

func TestViteProducao(t *testing.T) {
	dir := withAppsDir(t)
	writeFile(t, filepath.Join(dir, "painel/statics/build/.vite/manifest.json"), manifest)
	// um "hot" esquecido não vale fora de development
	writeFile(t, filepath.Join(dir, "painel/statics/build/hot"), "http://localhost:5173")

	tags, err := ViteTags("painel", "src/app.tsx", "src/extra.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(tags)
	for _, want := range []string{
		`<link rel="stylesheet" href="/statics/painel/build/assets/vendor-y2.css">`,
		`<link rel="stylesheet" href="/statics/painel/build/assets/app-def456.css">`,
		`<link rel="stylesheet" href="/statics/painel/build/assets/extra-9.css">`,
		`<link rel="modulepreload" href="/statics/painel/build/assets/vendor-x1.js">`,
		`<script type="module" src="/statics/painel/build/assets/app-abc123.js"></script>`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("faltou %s em\n%s", want, s)
		}
	}
	if strings.Contains(s, "localhost:5173") {
		t.Fatal("arquivo hot não pode valer em produção")
	}
	if v := ViteVersion("painel"); len(v) != 16 {
		t.Fatalf("versão = %q", v)
	}
	if _, err := ViteTags("painel", "src/nao-existe.tsx"); err == nil {
		t.Fatal("entry fora do manifest devia dar erro")
	}
}

func TestViteDesenvolvimento(t *testing.T) {
	dir := withAppsDir(t)
	SetDebug(true)
	writeFile(t, filepath.Join(dir, "painel/statics/build/hot"), "http://localhost:5173\n")
	tags, err := ViteTags("painel", "src/app.tsx")
	if err != nil {
		t.Fatal(err)
	}
	s := string(tags)
	if !strings.Contains(s, `src="http://localhost:5173/@vite/client"`) ||
		!strings.Contains(s, `src="http://localhost:5173/src/app.tsx"`) ||
		!strings.Contains(s, "@react-refresh") {
		t.Fatalf("tags de dev erradas:\n%s", s)
	}
	vue, _ := ViteTags("painel", "src/app.ts")
	if strings.Contains(string(vue), "@react-refresh") {
		t.Fatal("entry que não é React não leva o preâmbulo do Fast Refresh")
	}
}

func TestViteSemBuild(t *testing.T) {
	withAppsDir(t)
	if _, err := ViteTags("semapp", "src/app.tsx"); err == nil || !strings.Contains(err.Error(), "npm run build") {
		t.Fatalf("erro devia orientar a rodar o build: %v", err)
	}
	if ViteVersion("semapp") != "" {
		t.Fatal("sem build, versão vazia")
	}
}

func TestFragment(t *testing.T) {
	dir := withAppsDir(t)
	writeFile(t, filepath.Join(dir, "loja/templates/base.html"),
		`<html><body>{% block "conteudo" %}{% endblock %}</body></html>`)
	writeFile(t, filepath.Join(dir, "loja/templates/produtos.html"),
		`{% extends "base.html" %}{% block "conteudo" %}<table>{% block "linhas" %}{{ range .itens }}<tr><td>{{ . }}</td></tr>{{ end }}{% endblock %}</table>{% endblock %}`)

	data := map[string]any{"itens": []string{"a", "<b>"}}
	rec := httptest.NewRecorder()
	For("loja").Fragment(&router.Context{Writer: rec, Request: httptest.NewRequest("GET", "/", nil)}, "produtos.html", "linhas", data)
	if got := rec.Body.String(); got != "<tr><td>a</td></tr><tr><td>&lt;b&gt;</td></tr>" {
		t.Fatalf("fragmento = %q", got)
	}
	if strings.Contains(rec.Body.String(), "live.js") {
		t.Fatal("fragmento não leva o script do realtime")
	}
	s, err := PartialBlock("loja", "produtos.html", "linhas", data)
	if err != nil || !strings.HasPrefix(s, "<tr>") {
		t.Fatalf("PartialBlock = %q, %v", s, err)
	}
	if _, err := PartialBlock("loja", "produtos.html", "nao-existe", data); err == nil {
		t.Fatal("bloco inexistente devia dar erro")
	}
}
