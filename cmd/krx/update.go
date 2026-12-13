package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Dentro de core/, estes arquivos são do projeto (o startapp os altera) e
// sobrevivem ao update.
const (
	installedRel = "apps/installed.go"
	airRel       = "air/.air.toml"
)

// Arquivos da raiz que pertencem ao framework e são trocados no update.
// USE.md só é atualizado se o projeto o tiver. .env.example é do projeto
// (cada um tem as suas variáveis) e nunca é trocado: as variáveis novas do
// framework são avisadas.
var frameworkRootFiles = []string{"LICENSE", "NOTICE", "USE.md"}

func updatesRootFile(root, f string) bool {
	return f != "USE.md" || fileExists(filepath.Join(root, f))
}

// cmdUpdate: krx update [--version vX] [--force]
func cmdUpdate(args []string) error {
	var version, from string
	force := false
	for i := 0; i < len(args); i++ {
		key, val, hasVal := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		switch key {
		case "version", "v", "from":
			if !hasVal {
				if i+1 >= len(args) {
					return errorf("update: falta o valor de --%s", key)
				}
				i++
				val = args[i]
			}
			if key == "from" {
				from = val
			} else {
				version = val
			}
		case "force":
			force = true
		case "h", "help":
			return errHelp
		default:
			return errorf("update: argumento desconhecido: %s", args[i])
		}
	}

	root, err := findRoot(".")
	if err != nil {
		return err
	}
	if insideGitRepo(root) && !force {
		if dirty, err := gitDirty(root); err == nil && dirty {
			return errorf("há mudanças não commitadas — faça commit antes do update (ou use --force)")
		}
	}

	old, _ := readMarker(root)
	src, err := fetch(from, version)
	if err != nil {
		return err
	}
	defer src.Close()
	if !force && src.Commit != "" && src.Commit == old.Commit {
		fmt.Printf("o projeto já está na versão mais nova (%s)\n", describeRef(src.Ref, src.Commit))
		return nil
	}

	core := filepath.Join(root, "core")
	added, changed, removed := diffTrees(filepath.Join(src.Dir, "core"), core, func(rel string) bool {
		return rel == installedRel || rel == airRel || strings.HasPrefix(rel, "air/tmp/")
	})

	// backup em .krx/backup/<data>/ (pastas com ponto ficam fora do go build)
	backup := filepath.Join(root, ".krx", "backup", time.Now().Format("20060102-150405"))
	if err := copyTree(core, filepath.Join(backup, "core"), func(rel string, _ bool) bool { return rel == "air/tmp" }); err != nil {
		return errorf("backup: %v", err)
	}
	for _, f := range append([]string{"go.mod", "go.sum", "main.go", markerFile}, frameworkRootFiles...) {
		if fileExists(filepath.Join(root, f)) {
			_ = copyFile(filepath.Join(root, f), filepath.Join(backup, f), 0o644)
		}
	}

	installed, _ := os.ReadFile(filepath.Join(core, filepath.FromSlash(installedRel)))
	oldAir, _ := os.ReadFile(filepath.Join(core, filepath.FromSlash(airRel)))

	if err := os.RemoveAll(core); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(src.Dir, "core"), core, func(rel string, _ bool) bool { return rel == "air/tmp" }); err != nil {
		return errorf("copiar core/: %v (o backup está em %s; desfaça com krx rollback)", err, rel(root, backup))
	}
	if installed != nil {
		_ = os.WriteFile(filepath.Join(core, filepath.FromSlash(installedRel)), installed, 0o600)
	}
	if oldAir != nil {
		newAirPath := filepath.Join(core, filepath.FromSlash(airRel))
		newAir, _ := os.ReadFile(newAirPath)
		_ = os.WriteFile(newAirPath, mergeAirExcludes(newAir, oldAir), 0o644)
	}
	for _, f := range frameworkRootFiles {
		if p := filepath.Join(src.Dir, f); fileExists(p) && updatesRootFile(root, f) {
			_ = copyFile(p, filepath.Join(root, f), 0o644)
		}
	}
	fwExample := filepath.Join(src.Dir, ".env.example")
	newKeys := newEnvKeys(root, old.EnvKeys, fwExample)
	if len(newKeys) > 0 {
		_ = copyFile(fwExample, filepath.Join(backup, ".env.example.framework"), 0o644)
	}

	mainNote := ""
	if a, b := readOr(filepath.Join(root, "main.go")), readOr(filepath.Join(src.Dir, "main.go")); b != nil && !bytes.Equal(a, b) {
		_ = copyFile(filepath.Join(src.Dir, "main.go"), filepath.Join(backup, "main.go.novo"), 0o644)
		mainNote = rel(root, filepath.Join(backup, "main.go.novo"))
	}

	if err := mergeGoMod(root, filepath.Join(src.Dir, "go.mod")); err != nil {
		fmt.Fprintln(os.Stderr, "aviso: go.mod:", err)
	}

	fv := frameworkVersion(root)
	m := old
	m.Framework, m.Ref, m.Commit, m.Updated = fv, src.Ref, src.Commit, now()
	m.EnvKeys = envKeys(fwExample)
	_ = writeMarker(root, m)

	fmt.Printf("✓ framework atualizado: %s → %s (%s)\n", orDash(old.Framework), fv, describeRef(src.Ref, src.Commit))
	fmt.Printf("  core/: %d novos, %d alterados, %d removidos — apps/ não foi tocado\n", len(added), len(changed), len(removed))
	fmt.Printf("  backup: %s (desfaça com: krx rollback)\n", rel(root, backup))
	if mainNote != "" {
		fmt.Printf("  main.go do projeto difere do novo — compare com %s\n", mainNote)
	}
	if len(newKeys) > 0 {
		fmt.Printf("  variáveis novas do framework que o projeto não define: %s\n", strings.Join(newKeys, ", "))
		fmt.Printf("    (descrição no .env.example do framework: %s)\n", rel(root, filepath.Join(backup, ".env.example.framework")))
	}

	if have("go") {
		if err := run(root, "go", "build", "-o", os.DevNull, "."); err != nil {
			fmt.Fprintln(os.Stderr, "\n✗ o projeto não compila com a versão nova — ajuste o código ou desfaça com: krx rollback")
			return err
		}
		fmt.Println("✓ o projeto compila com a versão nova")
	}
	return nil
}

// cmdRollback restaura o backup mais recente do krx update.
func cmdRollback(args []string) error {
	if len(args) > 0 {
		return errorf("uso: krx rollback")
	}
	root, err := findRoot(".")
	if err != nil {
		return err
	}
	dir := filepath.Join(root, ".krx", "backup")
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) == 0 {
		return errorf("nenhum backup em %s", rel(root, dir))
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	latest := filepath.Join(dir, names[len(names)-1])
	if !fileExists(filepath.Join(latest, "core")) {
		return errorf("backup incompleto: %s", rel(root, latest))
	}
	if err := os.RemoveAll(filepath.Join(root, "core")); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(latest, "core"), filepath.Join(root, "core"), nil); err != nil {
		return err
	}
	for _, f := range append([]string{"go.mod", "go.sum", markerFile}, frameworkRootFiles...) {
		if p := filepath.Join(latest, f); fileExists(p) {
			_ = copyFile(p, filepath.Join(root, f), 0o644)
		}
	}
	m, ok := readMarker(root)
	if !ok { // backup antigo, sem o marcador
		m.Framework, m.Ref, m.Updated = frameworkVersion(root), "rollback "+names[len(names)-1], now()
		_ = writeMarker(root, m)
	}
	if err := os.RemoveAll(latest); err != nil {
		return err
	}
	fmt.Printf("✓ restaurado o backup %s (framework %s)\n", names[len(names)-1], m.Framework)
	return nil
}

// diffTrees compara os arquivos de next com os de cur.
func diffTrees(next, cur string, ignore func(rel string) bool) (added, changed, removed []string) {
	list := func(root string) map[string]string {
		out := map[string]string{}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			r, _ := filepath.Rel(root, p)
			r = filepath.ToSlash(r)
			if !ignore(r) {
				out[r] = p
			}
			return nil
		})
		return out
	}
	a, b := list(next), list(cur)
	for r, p := range a {
		q, ok := b[r]
		switch {
		case !ok:
			added = append(added, r)
		case !bytes.Equal(readOr(p), readOr(q)):
			changed = append(changed, r)
		}
	}
	for r := range b {
		if _, ok := a[r]; !ok {
			removed = append(removed, r)
		}
	}
	return
}

func readOr(p string) []byte {
	b, _ := os.ReadFile(p)
	return b
}

var reAirExclude = regexp.MustCompile(`(?m)^(\s*exclude_dir\s*=\s*\[)([^\]]*)\]`)

// mergeAirExcludes leva para o .air.toml novo as entradas apps/... que o
// startapp --react/--vue pôs no antigo.
func mergeAirExcludes(newAir, oldAir []byte) []byte {
	items := func(b []byte) []string {
		m := reAirExclude.FindSubmatch(b)
		if m == nil {
			return nil
		}
		var out []string
		for _, it := range strings.Split(string(m[2]), ",") {
			if it = strings.TrimSpace(it); it != "" {
				out = append(out, it)
			}
		}
		return out
	}
	cur := items(newAir)
	known := map[string]bool{}
	for _, it := range cur {
		known[strings.Trim(it, `"`)] = true
	}
	changed := false
	for _, it := range items(oldAir) {
		v := strings.Trim(it, `"`)
		if strings.HasPrefix(v, "apps/") && !known[v] {
			cur = append(cur, `"`+v+`"`)
			changed = true
		}
	}
	if !changed {
		return newAir
	}
	idx := reAirExclude.FindSubmatchIndex(newAir)
	var buf bytes.Buffer
	buf.Write(newAir[:idx[0]])
	buf.Write(newAir[idx[2]:idx[3]])
	buf.WriteString(strings.Join(cur, ", "))
	buf.WriteString("]")
	buf.Write(newAir[idx[1]:])
	return buf.Bytes()
}

type goMod struct {
	Go      string
	Require []struct {
		Path    string
		Version string
	}
}

func readGoMod(dir, file string) (*goMod, error) {
	out, err := output(dir, "go", "mod", "edit", "-json", file)
	if err != nil {
		return nil, err
	}
	var m goMod
	return &m, json.Unmarshal([]byte(out), &m)
}

// mergeGoMod sobe no go.mod do projeto o que a versão nova do framework
// exige (diretiva go e dependências) — nunca rebaixa nem remove nada — e
// roda go mod tidy.
func mergeGoMod(root, newGoMod string) error {
	if !have("go") {
		return errorf("Go não instalado; atualize as dependências à mão")
	}
	next, err := readGoMod(root, newGoMod)
	if err != nil {
		return err
	}
	cur, err := readGoMod(root, filepath.Join(root, "go.mod"))
	if err != nil {
		return err
	}
	var edits []string
	if compareGoVersion(next.Go, cur.Go) > 0 {
		edits = append(edits, "-go="+next.Go)
	}
	curVer := map[string]string{}
	for _, r := range cur.Require {
		curVer[r.Path] = r.Version
	}
	for _, r := range next.Require {
		if v, ok := curVer[r.Path]; !ok || compareSemver(r.Version, v) > 0 {
			edits = append(edits, "-require="+r.Path+"@"+r.Version)
		}
	}
	if len(edits) > 0 {
		if err := run(root, "go", append([]string{"mod", "edit"}, edits...)...); err != nil {
			return err
		}
		fmt.Printf("  go.mod: %d ajuste(s) vindos do framework\n", len(edits))
	}
	return run(root, "go", "mod", "tidy")
}

// envKeys lista (em ordem) as variáveis ativas de um arquivo .env.
func envKeys(p string) []string {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, _, ok := strings.Cut(line, "="); ok {
			if k = strings.TrimSpace(k); k != "" && !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// newEnvKeys devolve as variáveis do .env.example do framework novo que
// apareceram desde a última instalação (prev, guardado no .kyrux) e que o
// projeto ainda não define no .env nem no .env.example. Sem histórico, vale
// só a segunda condição.
func newEnvKeys(root string, prev []string, fwExample string) []string {
	known := map[string]bool{}
	for _, k := range prev {
		known[k] = true
	}
	for _, f := range []string{".env", ".env.example"} {
		for _, k := range envKeys(filepath.Join(root, f)) {
			known[k] = true
		}
	}
	var out []string
	for _, k := range envKeys(fwExample) {
		if !known[k] {
			out = append(out, k)
		}
	}
	return out
}

func rel(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil {
		return r
	}
	return p
}

func orDash(s string) string {
	if s == "" {
		return "?"
	}
	return s
}
