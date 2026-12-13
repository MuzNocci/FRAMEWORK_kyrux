package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// markerFile guarda a versão do framework instalada no projeto.
const markerFile = ".kyrux"

type marker struct {
	Framework string `json:"framework"`           // versão em core/settings ("0.7.52 (Beta)")
	Ref       string `json:"ref"`                 // tag ou branch baixada
	Commit    string `json:"commit,omitempty"`    // SHA
	Installed string `json:"installed,omitempty"` // primeira instalação
	Updated   string `json:"updated,omitempty"`   // último krx update
	// EnvKeys são as variáveis do .env.example do framework nessa versão:
	// o próximo update avisa só as que surgirem depois.
	EnvKeys []string `json:"env_keys,omitempty"`
}

func readMarker(root string) (marker, bool) {
	var m marker
	b, err := os.ReadFile(filepath.Join(root, markerFile))
	if err != nil {
		return m, false
	}
	return m, json.Unmarshal(b, &m) == nil
}

func writeMarker(root string, m marker) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(filepath.Join(root, markerFile), append(b, '\n'), 0o644)
}

var reFrameworkVersion = regexp.MustCompile(`Version:\s*"([^"]+)"`)

// frameworkVersion lê a versão declarada em core/settings/settings.go.
func frameworkVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "core", "settings", "settings.go"))
	if err != nil {
		return ""
	}
	if m := reFrameworkVersion.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

var errNotProject = errors.New("não é um projeto Kyrux (procurei go.mod com \"module kyrux\" e a pasta core/ daqui para cima)")

// findRoot sobe a partir de dir até achar a raiz de um projeto Kyrux.
func findRoot(dir string) (string, error) {
	dir, _ = filepath.Abs(dir)
	for {
		if isProject(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errNotProject
		}
		dir = parent
	}
}

func isProject(dir string) bool {
	if st, err := os.Stat(filepath.Join(dir, "core")); err != nil || !st.IsDir() {
		return false
	}
	f, err := os.Open(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module ")) == "kyrux"
		}
	}
	return false
}

// run executa um programa em dir com o terminal do usuário.
func run(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// output executa e devolve a saída padrão.
func output(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	return string(b), err
}

func have(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// passthrough roda "go run main.go <args>" na raiz do projeto: krx migrate,
// krx startapp blog, krx createsuperuser...
func passthrough(args []string) error {
	root, err := findRoot(".")
	if err != nil {
		return err
	}
	if !have("go") {
		return errors.New("o Go não está instalado (https://go.dev/dl/)")
	}
	err = run(root, "go", append([]string{"run", "main.go"}, args...)...)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		os.Exit(ee.ExitCode())
	}
	return err
}

// insideGitRepo diz se dir já está dentro de um repositório git.
func insideGitRepo(dir string) bool {
	if !have("git") {
		return false
	}
	cmd := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = dir
	out, err := cmd.Output() // fora de um repositório o git reclama no stderr: silencioso
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func gitDirty(dir string) (bool, error) {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = dir
	b, err := cmd.Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(b)) != "", nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func errorf(format string, a ...any) error { return fmt.Errorf(format, a...) }
