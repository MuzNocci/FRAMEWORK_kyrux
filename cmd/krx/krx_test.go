package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.2.3", "v1.2.3", 0},
		{"v1.10.0", "v1.9.9", 1},
		{"v1.2.3", "v1.2.3-rc.1", 1},
		{"v1.2.3-rc.2", "v1.2.3-rc.10", -1},
		{"v0.0.0-20260101000000-aaaaaaaaaaaa", "v0.0.0-20251231000000-bbbbbbbbbbbb", 1},
		{"v2.0.0+incompatible", "v1.9.0", 1},
		{"main", "v0.1.0", -1},
	}
	for _, c := range cases {
		if got := compareSemver(c.a, c.b); got != c.want {
			t.Errorf("compareSemver(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	if compareGoVersion("1.26.2", "1.26") != 1 || compareGoVersion("1.25", "1.26.0") != -1 || compareGoVersion("1.26", "1.26.0") != 0 {
		t.Error("compareGoVersion")
	}
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.WriteHeader(&tar.Header{Name: "fw-main/link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestExtractRecusaCaminhosParaFora(t *testing.T) {
	data := tarGz(t, map[string]string{
		"fw-main/core/x.go":        "package core",
		"../fora.txt":              "nao",
		"fw-main/a/../../../x.txt": "nao",
		"/abs.txt":                 "nao",
	})
	s, err := extractToTemp(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !fileExists(filepath.Join(s.Dir, "core", "x.go")) {
		t.Fatal("core/x.go devia existir (raiz fw-main/ removida)")
	}
	if fileExists(filepath.Join(filepath.Dir(s.Dir), "fora.txt")) || fileExists(filepath.Join(s.Dir, "link")) {
		t.Fatal("caminho para fora da raiz ou link não podem ser extraídos")
	}

	if _, err := extractToTemp(bytes.NewReader(tarGz(t, map[string]string{"x/README.md": "oi"}))); err == nil {
		t.Fatal("arquivo sem core/ devia ser recusado")
	}
}

func TestWriteEnvGeraChaves(t *testing.T) {
	dir := t.TempDir()
	example := "SECRET_KEY=troque\nSESSION_TTL=3600\nPASSWORD_PEPPER=troque\n# FIELD_ENCRYPTION_KEY=comentada\nFIELD_ENCRYPTION_KEY=troque\n"
	_ = os.WriteFile(filepath.Join(dir, ".env.example"), []byte(example), 0o644)
	if err := writeEnv(dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".env"))
	env := string(b)
	if strings.Contains(env, "=troque") || !strings.Contains(env, "SESSION_TTL=3600") || !strings.Contains(env, "# FIELD_ENCRYPTION_KEY=comentada") {
		t.Fatalf(".env:\n%s", env)
	}
	if !regexp.MustCompile(`(?m)^SECRET_KEY=[0-9a-f]{64}$`).MatchString(env) {
		t.Fatalf("SECRET_KEY devia ter 64 hexas:\n%s", env)
	}
	if st, _ := os.Stat(filepath.Join(dir, ".env")); st.Mode().Perm() != 0o600 {
		t.Fatalf(".env com permissão %v", st.Mode().Perm())
	}
	// segunda chamada não sobrescreve
	_ = writeEnv(dir)
	b2, _ := os.ReadFile(filepath.Join(dir, ".env"))
	if !bytes.Equal(b, b2) {
		t.Fatal(".env existente não pode ser trocado")
	}
}

func TestParseInstall(t *testing.T) {
	o, rest, err := parseInstall("new", []string{"meu", "--react", "--version", "v1.0.0", "--app=painel", "--no-git"})
	if err != nil || len(rest) != 1 || rest[0] != "meu" || o.frontend != "react" || o.version != "v1.0.0" || o.app != "painel" || !o.noGit {
		t.Fatalf("%+v %v %v", o, rest, err)
	}
	if _, _, err := parseInstall("new", []string{"--react", "--vue"}); err == nil {
		t.Error("--react e --vue juntos devia dar erro")
	}
	if _, _, err := parseInstall("new", []string{"--vue", "--app", "Meu-App"}); err == nil {
		t.Error("nome de app inválido devia dar erro")
	}
	if _, _, err := parseInstall("new", []string{"--xpto"}); err == nil {
		t.Error("flag desconhecida devia dar erro")
	}
}

func TestDirIsEmpty(t *testing.T) {
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	if ok, _ := dirIsEmpty(dir); !ok {
		t.Error(".git sozinho conta como vazia")
	}
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o644)
	if ok, extra := dirIsEmpty(dir); ok || extra != "a.txt" {
		t.Error("a.txt devia impedir")
	}
}

func TestMergeAirExcludes(t *testing.T) {
	old := []byte("[build]\n  exclude_dir = [\"core/air/tmp\", \"statics\", \"apps/painel/frontend\"]\n")
	next := []byte("[build]\n  exclude_dir = [\"core/air/tmp\", \"vendor\", \"statics\"]\n  delay = 400\n")
	got := string(mergeAirExcludes(next, old))
	want := `exclude_dir = ["core/air/tmp", "vendor", "statics", "apps/painel/frontend"]`
	if !strings.Contains(got, want) || !strings.Contains(got, "delay = 400") {
		t.Fatalf("got:\n%s", got)
	}
	if string(mergeAirExcludes(next, next)) != string(next) {
		t.Error("sem apps/ no antigo, o novo fica igual")
	}
}

func TestDiffTreesEMissingEnv(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	write := func(root, rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	write(a, "x.go", "1")
	write(a, "novo.go", "n")
	write(a, "apps/installed.go", "novo")
	write(b, "x.go", "2")
	write(b, "velho.go", "v")
	write(b, "apps/installed.go", "projeto")
	added, changed, removed := diffTrees(a, b, func(r string) bool { return r == installedRel })
	if strings.Join(added, ",") != "novo.go" || strings.Join(changed, ",") != "x.go" || strings.Join(removed, ",") != "velho.go" {
		t.Fatalf("added=%v changed=%v removed=%v", added, changed, removed)
	}

	// framework novo: A, C, D, E, F. Já existia (marcador): A, D. O projeto
	// define C no .env e E no .env.example. Nova de verdade: F.
	root := t.TempDir()
	fw := filepath.Join(t.TempDir(), ".env.example")
	_ = os.WriteFile(fw, []byte("A=1\n# B=2\nC=3\nD=4\nE=5\nF=6\n"), 0o644)
	write(root, ".env", "C=x\n")
	write(root, ".env.example", "E=y\n")
	if got := strings.Join(newEnvKeys(root, []string{"A", "D"}, fw), ","); got != "F" {
		t.Fatalf("novas = %q", got)
	}
	// sem histórico: tudo o que o projeto não define
	if got := strings.Join(newEnvKeys(root, nil, fw), ","); got != "A,D,F" {
		t.Fatalf("novas sem histórico = %q", got)
	}
}

func TestFindRoot(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "core"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "apps", "blog"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module kyrux\n\ngo 1.26\n"), 0o644)
	got, err := findRoot(filepath.Join(root, "apps", "blog"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(root)
	if g, _ := filepath.EvalSymlinks(got); g != want {
		t.Fatalf("raiz = %s, want %s", got, root)
	}
	other := t.TempDir()
	_ = os.WriteFile(filepath.Join(other, "go.mod"), []byte("module outro\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(other, "core"), 0o755)
	if isProject(other) {
		t.Error("module outro não é projeto Kyrux")
	}
}

// TestBackupAplicaERestaura: o update troca core/ preservando installed.go e
// o rollback volta tudo, inclusive apagando o que o update criou.
func TestBackupAplicaERestaura(t *testing.T) {
	root, src := t.TempDir(), t.TempDir()
	write := func(base, rel, body string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	write(root, "core/x.go", "velho")
	write(root, "core/so_velho.go", "v")
	write(root, "core/apps/installed.go", "do projeto")
	write(root, "LICENSE", "lic velha")
	write(root, "go.mod", "module kyrux\n")
	write(src, "core/x.go", "novo")
	write(src, "core/apps/installed.go", "do framework")
	write(src, "LICENSE", "lic nova")
	write(src, "NOTICE", "notice")
	write(src, "USE.md", "docs")

	backup := filepath.Join(root, ".krx", "backup", "1")
	created, err := makeBackup(root, backup)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyUpdate(root, src, &created); err != nil {
		t.Fatal(err)
	}
	if string(readOr(filepath.Join(root, "core/x.go"))) != "novo" || fileExists(filepath.Join(root, "core/so_velho.go")) {
		t.Fatal("core/ devia ser a versão nova")
	}
	if string(readOr(filepath.Join(root, "core/apps/installed.go"))) != "do projeto" {
		t.Fatal("installed.go do projeto devia ser mantido")
	}
	if !fileExists(filepath.Join(root, "NOTICE")) || fileExists(filepath.Join(root, "USE.md")) {
		t.Fatal("NOTICE entra; USE.md só se o projeto já tiver")
	}
	_ = writeMarker(root, marker{Framework: "novo"})

	if err := restoreBackup(root, backup, readCreated(backup)); err != nil {
		t.Fatal(err)
	}
	if string(readOr(filepath.Join(root, "core/x.go"))) != "velho" || !fileExists(filepath.Join(root, "core/so_velho.go")) ||
		string(readOr(filepath.Join(root, "LICENSE"))) != "lic velha" {
		t.Fatal("rollback devia voltar core/ e LICENSE")
	}
	if fileExists(filepath.Join(root, "NOTICE")) || fileExists(filepath.Join(root, markerFile)) {
		t.Fatal("arquivos criados pelo update (NOTICE, .kyrux) deviam sumir no rollback")
	}
}
