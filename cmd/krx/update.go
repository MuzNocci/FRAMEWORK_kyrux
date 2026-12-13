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

type updateOpts struct {
	version, from               string
	force, dryRun, noTest, keep bool
}

func parseUpdate(args []string) (*updateOpts, error) {
	o := &updateOpts{}
	for i := 0; i < len(args); i++ {
		key, val, hasVal := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		switch key {
		case "version", "v", "from":
			if !hasVal {
				if i+1 >= len(args) {
					return nil, errorf("update: falta o valor de --%s", key)
				}
				i++
				val = args[i]
			}
			if key == "from" {
				o.from = val
			} else {
				o.version = val
			}
		case "force":
			o.force = true
		case "dry-run", "check":
			o.dryRun = true
		case "no-test":
			o.noTest = true
		case "keep":
			o.keep = true
		case "h", "help":
			return nil, errHelp
		default:
			return nil, errorf("update: argumento desconhecido: %s", args[i])
		}
	}
	return o, nil
}

// cmdUpdate: krx update [--version vX] [--dry-run] [--no-test] [--keep] [--force]
//
// Troca core/ pela versão do framework no GitHub sem deixar a aplicação
// quebrada: compila e roda os testes dos apps antes; aplica com backup;
// compila e testa de novo; se algo falhar, desfaz sozinho.
func cmdUpdate(args []string) error {
	o, err := parseUpdate(args)
	if err != nil {
		return err
	}
	root, err := findRoot(".")
	if err != nil {
		return err
	}
	if !o.dryRun && insideGitRepo(root) && !o.force {
		if dirty, err := gitDirty(root); err == nil && dirty {
			return errorf("há mudanças não commitadas — faça commit antes do update (ou use --force)")
		}
	}

	old, _ := readMarker(root)
	src, err := fetch(o.from, o.version)
	if err != nil {
		return err
	}
	defer src.Close()
	if !o.force && src.Commit != "" && src.Commit == old.Commit {
		fmt.Printf("o projeto já está na versão mais nova (%s)\n", describeRef(src.Ref, src.Commit))
		return nil
	}

	core := filepath.Join(root, "core")
	added, changed, removed := diffTrees(filepath.Join(src.Dir, "core"), core, func(rel string) bool {
		return rel == installedRel || rel == airRel || strings.HasPrefix(rel, "air/tmp/")
	})
	fwExample := filepath.Join(src.Dir, ".env.example")
	newKeys := newEnvKeys(root, old.EnvKeys, fwExample)
	nextVersion := frameworkVersion(src.Dir)

	if o.dryRun {
		fmt.Printf("framework: %s → %s (%s)\n", orDash(old.Framework), orDash(nextVersion), describeRef(src.Ref, src.Commit))
		printFiles("novos", added)
		printFiles("alterados", changed)
		printFiles("removidos", removed)
		if len(added)+len(changed)+len(removed) == 0 {
			fmt.Println("  core/ já é igual à versão nova")
		}
		if have("go") {
			if edits, err := goModEdits(root, filepath.Join(src.Dir, "go.mod")); err == nil && len(edits) > 0 {
				fmt.Printf("  go.mod: %s\n", strings.Join(edits, " "))
			}
		}
		if len(newKeys) > 0 {
			fmt.Printf("  variáveis novas do framework: %s\n", strings.Join(newKeys, ", "))
		}
		fmt.Println("nada foi alterado (--dry-run)")
		return nil
	}

	// 1) o projeto precisa estar saudável antes — senão não há como saber se
	// o update quebrou algo
	if !have("go") {
		return errorf("o update precisa do Go para conferir a aplicação (https://go.dev/dl/)")
	}
	fmt.Println("conferindo o projeto antes do update...")
	if err := buildProject(root); err != nil && !o.force {
		return errorf("o projeto não compila nem antes do update — corrija primeiro (ou use --force)")
	}
	testsBaseline := false
	if !o.noTest && hasAppTests(root) {
		if err := testApps(root); err == nil {
			testsBaseline = true
			fmt.Println("✓ testes dos apps passando")
		} else {
			fmt.Fprintln(os.Stderr, "aviso: testes dos apps já falham antes do update — não serão usados como critério")
		}
	}

	// 2) backup e aplicação
	backup := filepath.Join(root, ".krx", "backup", time.Now().Format("20060102-150405"))
	created, err := makeBackup(root, backup)
	if err != nil {
		return errorf("backup: %v", err)
	}
	fail := func(stage string, cause error) error {
		if o.keep {
			fmt.Fprintf(os.Stderr, "\n✗ %s — mantido como está (--keep); desfaça com: krx rollback\n", stage)
			return cause
		}
		if rerr := restoreBackup(root, backup, created); rerr != nil {
			return errorf("%s, e o rollback automático falhou: %v — o backup está em %s", stage, rerr, rel(root, backup))
		}
		_ = os.RemoveAll(backup)
		fmt.Fprintf(os.Stderr, "\n✗ %s — update desfeito automaticamente; a aplicação continua como estava\n", stage)
		return cause
	}

	if err := applyUpdate(root, src.Dir, &created); err != nil {
		return fail("falha ao copiar a versão nova", err)
	}
	if err := mergeGoMod(root, filepath.Join(src.Dir, "go.mod")); err != nil {
		return fail("não foi possível ajustar o go.mod", err)
	}
	_ = writeCreated(backup, created)

	// 3) conferência depois
	fmt.Println("conferindo o projeto com a versão nova...")
	if err := buildProject(root); err != nil {
		return fail("o projeto não compila com a versão nova", err)
	}
	if testsBaseline {
		if err := testApps(root); err != nil {
			return fail("os testes dos apps falharam com a versão nova", err)
		}
	}

	mainNote := ""
	if a, b := readOr(filepath.Join(root, "main.go")), readOr(filepath.Join(src.Dir, "main.go")); b != nil && !bytes.Equal(a, b) {
		_ = copyFile(filepath.Join(src.Dir, "main.go"), filepath.Join(backup, "main.go.novo"), 0o644)
		mainNote = rel(root, filepath.Join(backup, "main.go.novo"))
	}
	if len(newKeys) > 0 {
		_ = copyFile(fwExample, filepath.Join(backup, ".env.example.framework"), 0o644)
	}

	fv := frameworkVersion(root)
	m := old
	m.Framework, m.Ref, m.Commit, m.Updated = fv, src.Ref, src.Commit, now()
	m.EnvKeys = envKeys(fwExample)
	_ = writeMarker(root, m)

	fmt.Printf("\n✓ framework atualizado: %s → %s (%s)\n", orDash(old.Framework), fv, describeRef(src.Ref, src.Commit))
	fmt.Printf("  core/: %d novos, %d alterados, %d removidos — apps/ não foi tocado\n", len(added), len(changed), len(removed))
	if testsBaseline {
		fmt.Println("  compila e os testes dos apps passam")
	} else {
		fmt.Println("  compila (sem testes de apps para conferir)")
	}
	fmt.Printf("  backup: %s (desfaça com: krx rollback)\n", rel(root, backup))
	if mainNote != "" {
		fmt.Printf("  main.go do projeto difere do novo — compare com %s\n", mainNote)
	}
	if len(newKeys) > 0 {
		fmt.Printf("  variáveis novas do framework que o projeto não define: %s\n", strings.Join(newKeys, ", "))
		fmt.Printf("    (descrição no .env.example do framework: %s)\n", rel(root, filepath.Join(backup, ".env.example.framework")))
	}
	return nil
}

func printFiles(label string, files []string) {
	if len(files) == 0 {
		return
	}
	sort.Strings(files)
	fmt.Printf("  core/ %s (%d):\n", label, len(files))
	for i, f := range files {
		if i == 40 {
			fmt.Printf("    ... e mais %d\n", len(files)-40)
			break
		}
		fmt.Println("    " + f)
	}
}

// buildProject compila a aplicação (o main e tudo o que ele importa).
func buildProject(root string) error {
	return run(root, "go", "build", "-o", os.DevNull, ".")
}

func hasAppTests(root string) bool {
	found := false
	_ = filepath.WalkDir(filepath.Join(root, "apps"), func(p string, d os.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipDir
		}
		if d.IsDir() && (d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), "_test.go") {
			found = true
		}
		return nil
	})
	return found
}

// testApps roda os testes do código do projeto (apps/), não os do framework.
func testApps(root string) error {
	return run(root, "go", "test", "./apps/...")
}

// arquivos de fora de core/ que o update pode mudar, e por isso vão no backup
func backupRootFiles() []string {
	return append([]string{"go.mod", "go.sum", markerFile}, frameworkRootFiles...)
}

// makeBackup copia core/ e os arquivos da raiz para dir. created recebe os
// arquivos da raiz que ainda não existem (o rollback os apaga).
func makeBackup(root, dir string) ([]string, error) {
	if err := copyTree(filepath.Join(root, "core"), filepath.Join(dir, "core"), func(rel string, _ bool) bool { return rel == "air/tmp" }); err != nil {
		return nil, err
	}
	var created []string
	for _, f := range append(backupRootFiles(), "main.go") {
		if fileExists(filepath.Join(root, f)) {
			if err := copyFile(filepath.Join(root, f), filepath.Join(dir, f), 0o644); err != nil {
				return nil, err
			}
		} else if f != "main.go" {
			created = append(created, f)
		}
	}
	return created, writeCreated(dir, created)
}

const createdFile = ".krx-created"

func writeCreated(dir string, created []string) error {
	return os.WriteFile(filepath.Join(dir, createdFile), []byte(strings.Join(created, "\n")), 0o644)
}

func readCreated(dir string) []string {
	var out []string
	for _, l := range strings.Split(string(readOr(filepath.Join(dir, createdFile))), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// applyUpdate troca core/ e os arquivos do framework na raiz.
func applyUpdate(root, srcDir string, created *[]string) error {
	core := filepath.Join(root, "core")
	installed, _ := os.ReadFile(filepath.Join(core, filepath.FromSlash(installedRel)))
	oldAir, _ := os.ReadFile(filepath.Join(core, filepath.FromSlash(airRel)))

	if err := os.RemoveAll(core); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(srcDir, "core"), core, func(rel string, _ bool) bool { return rel == "air/tmp" }); err != nil {
		return err
	}
	if installed != nil {
		if err := os.WriteFile(filepath.Join(core, filepath.FromSlash(installedRel)), installed, 0o600); err != nil {
			return err
		}
	}
	if oldAir != nil {
		p := filepath.Join(core, filepath.FromSlash(airRel))
		if err := os.WriteFile(p, mergeAirExcludes(readOr(p), oldAir), 0o644); err != nil {
			return err
		}
	}
	for _, f := range frameworkRootFiles {
		if p := filepath.Join(srcDir, f); fileExists(p) && updatesRootFile(root, f) {
			if err := copyFile(p, filepath.Join(root, f), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// restoreBackup volta core/ e os arquivos da raiz ao que estava no backup,
// e apaga os arquivos que o update criou.
func restoreBackup(root, dir string, created []string) error {
	if !fileExists(filepath.Join(dir, "core")) {
		return errorf("backup incompleto: %s", rel(root, dir))
	}
	if err := os.RemoveAll(filepath.Join(root, "core")); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(dir, "core"), filepath.Join(root, "core"), nil); err != nil {
		return err
	}
	for _, f := range backupRootFiles() {
		if p := filepath.Join(dir, f); fileExists(p) {
			if err := copyFile(p, filepath.Join(root, f), 0o644); err != nil {
				return err
			}
		}
	}
	for _, f := range created {
		_ = os.Remove(filepath.Join(root, f))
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
	if err != nil {
		return errorf("nenhum backup em %s", rel(root, dir))
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return errorf("nenhum backup em %s", rel(root, dir))
	}
	sort.Strings(names)
	latest := filepath.Join(dir, names[len(names)-1])
	if err := restoreBackup(root, latest, readCreated(latest)); err != nil {
		return err
	}
	if err := os.RemoveAll(latest); err != nil {
		return err
	}
	fmt.Printf("✓ restaurado o backup %s (framework %s)\n", names[len(names)-1], orDash(frameworkVersion(root)))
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

// goModEdits calcula o que o go.mod do projeto precisa para a versão nova
// do framework (diretiva go e dependências) — nunca rebaixa nem remove.
func goModEdits(root, newGoMod string) ([]string, error) {
	next, err := readGoMod(root, newGoMod)
	if err != nil {
		return nil, err
	}
	cur, err := readGoMod(root, filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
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
	return edits, nil
}

// mergeGoMod aplica goModEdits e roda go mod tidy.
func mergeGoMod(root, newGoMod string) error {
	edits, err := goModEdits(root, newGoMod)
	if err != nil {
		return err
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
