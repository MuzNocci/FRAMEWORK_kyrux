package cli

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseStartAppFlags(t *testing.T) {
	cases := []struct {
		in      []string
		want    string
		wantErr bool
	}{
		{nil, "", false},
		{[]string{"--react"}, "react", false},
		{[]string{"--vue"}, "vue", false},
		{[]string{"--react", "--vue"}, "", true},
		{[]string{"--svelte"}, "", true},
	}
	for _, c := range cases {
		got, err := parseStartAppFlags(c.in)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%v: got %q, %v", c.in, got, err)
		}
	}
}

// TestStartFrontendApp gera os dois sabores num diretório temporário e
// confere os arquivos, o Go gerado (compila sintaticamente), o installed.go
// e o exclude_dir do Air — que o removeapp desfaz.
func TestStartFrontendApp(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	for _, d := range []string{"core/apps", "core/air"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(installedFile, []byte("package apps\n"), 0o600)
	_ = os.WriteFile(airConfig, []byte("[build]\n  exclude_dir = [\"core/air/tmp\", \"statics\"]\n  delay = 500\n"), 0o600)

	for _, fe := range []struct{ name, flavor, entry, page string }{
		{"painel", "react", "src/app.tsx", "src/pages/Home.tsx"},
		{"loja", "vue", "src/app.ts", "src/pages/Home.vue"},
	} {
		if err := startFrontendApp(fe.name, fe.flavor); err != nil {
			t.Fatalf("%s: %v", fe.flavor, err)
		}
		base := filepath.Join("apps", fe.name)
		for _, f := range []string{"routes.go", "views/views.go", "templates/app.html", "frontend/package.json",
			"frontend/vite.config.ts", "frontend/" + fe.entry, "frontend/" + fe.page} {
			if _, err := os.Stat(filepath.Join(base, f)); err != nil {
				t.Errorf("%s: falta %s", fe.flavor, f)
			}
		}
		for _, f := range []string{"routes.go", "views/views.go"} {
			if _, err := parser.ParseFile(token.NewFileSet(), filepath.Join(base, f), nil, 0); err != nil {
				t.Errorf("%s/%s não é Go válido: %v", fe.flavor, f, err)
			}
		}
		root, _ := os.ReadFile(filepath.Join(base, "templates/app.html"))
		if !strings.Contains(string(root), `{{ vite "`+fe.name+`" "`+fe.entry+`" }}`) || !strings.Contains(string(root), "{{ .inertia }}") {
			t.Errorf("%s: app.html sem vite/inertia:\n%s", fe.flavor, root)
		}
		vc, _ := os.ReadFile(filepath.Join(base, "frontend/vite.config.ts"))
		if !strings.Contains(string(vc), `"/statics/`+fe.name+`/build/"`) {
			t.Errorf("%s: base do Vite errada:\n%s", fe.flavor, vc)
		}
	}

	if err := startFrontendApp("painel", "react"); err == nil {
		t.Error("app existente devia dar erro")
	}

	inst, _ := os.ReadFile(installedFile)
	if !strings.Contains(string(inst), `"kyrux/apps/painel"`) || !strings.Contains(string(inst), `"kyrux/apps/loja"`) {
		t.Errorf("installed.go:\n%s", inst)
	}
	air, _ := os.ReadFile(airConfig)
	want := `exclude_dir = ["core/air/tmp", "statics", "apps/painel/frontend", "apps/loja/frontend"]`
	if !strings.Contains(string(air), want) || !strings.Contains(string(air), "delay = 500") {
		t.Errorf(".air.toml:\n%s", air)
	}

	// idempotente, e a remoção tira só o app pedido
	_ = airExclude("apps/painel/frontend", true)
	_ = airExclude("apps/painel/frontend", false)
	air, _ = os.ReadFile(airConfig)
	if !strings.Contains(string(air), `exclude_dir = ["core/air/tmp", "statics", "apps/loja/frontend"]`) {
		t.Errorf(".air.toml depois da remoção:\n%s", air)
	}
}
