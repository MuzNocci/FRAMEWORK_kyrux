package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Do repositório do framework, ficam de fora do projeto novo: o próprio krx,
// a configuração do repositório e as notas de benchmark. README.md e
// .gitignore são gerados para o projeto.
var skipOnInstall = map[string]bool{
	".git": true, ".github": true, "cmd": true, "benchmark": true, "BENCHMARK.md": true,
	".env": true, "README.md": true, ".gitignore": true, ".claude": true, ".vscode": true,
	"core/air/tmp": true,
}

// O que pode existir numa pasta "vazia" antes do krx install.
var allowedBeforeInstall = map[string]bool{".git": true, ".idea": true, ".vscode": true, ".DS_Store": true}

var validProject = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var validApp = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

type installOpts struct {
	version, from, app, frontend string
	force, noGit, noNpm, noAir   bool
}

// parseInstall lê as flags (em qualquer posição) e devolve os argumentos.
func parseInstall(name string, args []string) (*installOpts, []string, error) {
	o := &installOpts{app: "web"}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			rest = append(rest, a)
			continue
		}
		key, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		needVal := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", errorf("%s: falta o valor de --%s", name, key)
			}
			i++
			return args[i], nil
		}
		var err error
		switch key {
		case "version", "v":
			o.version, err = needVal()
		case "from":
			o.from, err = needVal()
		case "app":
			o.app, err = needVal()
		case "react", "vue":
			if o.frontend != "" && o.frontend != key {
				return nil, nil, errorf("use só uma das flags --react ou --vue")
			}
			o.frontend = key
		case "force":
			o.force = true
		case "no-git":
			o.noGit = true
		case "no-npm":
			o.noNpm = true
		case "no-air":
			o.noAir = true
		case "h", "help":
			return nil, nil, errHelp
		default:
			return nil, nil, errorf("%s: flag desconhecida: %s", name, a)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if o.frontend != "" && !validApp.MatchString(o.app) {
		return nil, nil, errorf("nome de app inválido %q: use letras minúsculas, números e _", o.app)
	}
	return o, rest, nil
}

// cmdNew: krx new <projeto> — cria a pasta e instala nela.
func cmdNew(args []string) error {
	o, rest, err := parseInstall("new", args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errorf("uso: krx new <projeto> [--react|--vue] [--version vX.Y.Z]")
	}
	name := rest[0]
	if !validProject.MatchString(name) {
		return errorf("nome de projeto inválido: %q", name)
	}
	if fileExists(name) && !o.force {
		if empty, _ := dirIsEmpty(name); !empty {
			return errorf("a pasta %s já existe e não está vazia (use --force para instalar mesmo assim)", name)
		}
	}
	if err := os.MkdirAll(name, 0o755); err != nil {
		return err
	}
	return install(name, o, true)
}

// cmdInstall: krx install — instala na pasta atual.
func cmdInstall(args []string) error {
	o, rest, err := parseInstall("install", args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errorf("krx install instala na pasta atual; para uma pasta nova use: krx new %s", rest[0])
	}
	if !o.force {
		if empty, extra := dirIsEmpty("."); !empty {
			return errorf("a pasta atual não está vazia (%s); use --force para instalar mesmo assim, ou krx new <projeto>", extra)
		}
	}
	return install(".", o, false)
}

// dirIsEmpty ignora .git e arquivos de editor.
func dirIsEmpty(dir string) (bool, string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return true, ""
	}
	for _, e := range ents {
		if !allowedBeforeInstall[e.Name()] {
			return false, e.Name()
		}
	}
	return true, ""
}

func install(dir string, o *installOpts, created bool) error {
	abs, _ := filepath.Abs(dir)
	src, err := fetch(o.from, o.version)
	if err != nil {
		if created {
			if empty, _ := dirIsEmpty(dir); empty {
				_ = os.Remove(dir)
			}
		}
		return err
	}
	defer src.Close()

	fmt.Printf("instalando em %s...\n", abs)
	if err := copyTree(src.Dir, dir, func(rel string, isDir bool) bool { return skipOnInstall[rel] }); err != nil {
		return err
	}
	for _, d := range []string{"apps", "database/migrations", "medias", "statics"} {
		_ = os.MkdirAll(filepath.Join(dir, d), 0o755)
	}

	project := filepath.Base(abs)
	if err := writeEnv(dir); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(projectGitignore), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(strings.ReplaceAll(projectReadme, "{{PROJETO}}", project)), 0o644); err != nil {
		return err
	}
	fv := frameworkVersion(dir)
	if err := writeMarker(dir, marker{Framework: fv, Ref: src.Ref, Commit: src.Commit, Installed: now(),
		EnvKeys: envKeys(filepath.Join(dir, ".env.example"))}); err != nil {
		return err
	}
	fmt.Printf("✓ Kyrux Framework %s instalado; .env gerado com chaves novas\n", fv)

	if have("go") {
		fmt.Println("baixando as dependências Go...")
		if err := run(dir, "go", "mod", "download"); err != nil {
			fmt.Fprintln(os.Stderr, "aviso: go mod download falhou; rode de novo depois:", err)
		}
		if !o.noAir && !have("air") && !fileExists(filepath.Join(goBin(), "air")) {
			fmt.Println("instalando o Air (hot reload)...")
			if err := run(dir, "go", "install", "github.com/air-verse/air@latest"); err != nil {
				fmt.Fprintln(os.Stderr, "aviso: não foi possível instalar o Air:", err)
			}
		}
	} else {
		fmt.Fprintln(os.Stderr, "aviso: o Go não está instalado — instale em https://go.dev/dl/ (1.26.2+)")
	}

	if !o.noGit && have("git") && !insideGitRepo(dir) {
		if err := run(dir, "git", "init", "-q"); err == nil {
			fmt.Println("✓ repositório git criado")
		}
	}

	if o.frontend != "" {
		if !have("go") {
			return errorf("--%s precisa do Go instalado", o.frontend)
		}
		if err := run(dir, "go", "run", "main.go", "startapp", o.app, "--"+o.frontend); err != nil {
			return errorf("criar o app %s: %v", o.app, err)
		}
		fe := filepath.Join(dir, "apps", o.app, "frontend")
		switch {
		case o.noNpm:
		case !have("npm"):
			fmt.Fprintln(os.Stderr, "aviso: npm não encontrado — instale o Node.js e rode npm install em", fe)
		default:
			fmt.Println("instalando o frontend (npm install)...")
			if err := run(fe, "npm", "install", "--no-audit", "--no-fund"); err != nil {
				fmt.Fprintln(os.Stderr, "aviso: npm install falhou:", err)
			}
		}
	}

	fmt.Println()
	fmt.Println("pronto! próximos passos:")
	if created {
		fmt.Printf("  cd %s\n", dir)
	}
	fmt.Println("  krx dev                 # servidor com hot reload em http://localhost:8000")
	if o.frontend != "" {
		fmt.Printf("  cd apps/%s/frontend && npm run dev   # em outro terminal\n", o.app)
	}
	fmt.Println("  krx startapp blog       # cria um app (ou --react / --vue)")
	fmt.Println("  krx help                # todos os comandos")
	return nil
}

func goBin() string {
	if b := os.Getenv("GOBIN"); b != "" {
		return b
	}
	if p := os.Getenv("GOPATH"); p != "" {
		return filepath.Join(p, "bin")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "go", "bin")
}

var reEnvLine = regexp.MustCompile(`(?m)^(SECRET_KEY|PASSWORD_PEPPER|FIELD_ENCRYPTION_KEY)=.*$`)

// writeEnv cria o .env a partir do .env.example, com chaves aleatórias.
func writeEnv(dir string) error {
	envPath := filepath.Join(dir, ".env")
	if fileExists(envPath) {
		fmt.Println("• .env já existe — mantido")
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, ".env.example"))
	if err != nil {
		return errorf("o framework baixado não tem .env.example: %v", err)
	}
	out := reEnvLine.ReplaceAllStringFunc(string(b), func(line string) string {
		key, _, _ := strings.Cut(line, "=")
		switch key {
		case "SECRET_KEY":
			return key + "=" + randHex(32)
		default: // PASSWORD_PEPPER, FIELD_ENCRYPTION_KEY: 32 bytes em base64
			return key + "=" + randB64(32)
		}
	})
	return os.WriteFile(envPath, []byte(out), 0o600)
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func randHex(n int) string { return hex.EncodeToString(randBytes(n)) }
func randB64(n int) string { return base64.StdEncoding.EncodeToString(randBytes(n)) }

const projectGitignore = `# Ambiente — nunca versione o .env (tem as chaves do projeto)
.env
.env.*
!.env.example

# Build
/bin/
/tmp/
/core/air/tmp/

# Dependências do frontend (apps com --react/--vue)
node_modules/
apps/*/statics/build/hot

# Banco local (SQLite de desenvolvimento); as migrations são versionadas
/database/*
!/database/migrations/

# Uploads — em produção use um storage externo
/medias/*
!/medias/.gitkeep

# Logs em arquivo (LOG_CHANNEL=single/daily)
/storage/logs/

# Backups do krx update
/.krx/

# Testes
*.test
*.out
coverage.out
coverage.html

# Editor e sistema
.vscode/
.idea/
*.swp
*~
.DS_Store
Thumbs.db
`

const projectReadme = `# {{PROJETO}}

Projeto feito com o [Kyrux Framework](https://framework.kyrux.com.br).

## Rodar

` + "```bash" + `
krx dev              # desenvolvimento, com hot reload (APP_ENV=development no .env)
` + "```" + `

## Comandos

` + "```bash" + `
krx startapp <nome>            # novo app (--react ou --vue para páginas React/Vue)
krx makemigrations && krx migrate
krx createsuperuser
krx update                     # atualiza o framework (core/) sem mexer nos apps
krx help
` + "```" + `

Documentação: [framework.kyrux.com.br/docs](https://framework.kyrux.com.br/docs/) — e ` + "`USE.md`" + ` neste projeto.
`
