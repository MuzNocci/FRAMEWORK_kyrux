// Command krx instala e atualiza o Kyrux Framework e repassa os comandos do
// projeto (krx migrate = go run main.go migrate).
//
//	go install github.com/MuzNocci/FRAMEWORK_kyrux/cmd/krx@latest
//
//	krx new meu-projeto --react
//	krx install              # na pasta atual
//	krx start                # servidor (= go run main.go), com hot reload em development
//	krx update               # atualiza core/ sem mexer nos apps
package main

import (
	"errors"
	"fmt"
	"os"
	"runtime/debug"
)

const modulePath = "github.com/MuzNocci/FRAMEWORK_kyrux/cmd/krx"

var errHelp = errors.New("help")

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		if errors.Is(err, errHelp) {
			usage()
			return
		}
		fmt.Fprintln(os.Stderr, "krx:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		usage()
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "new":
		return cmdNew(rest)
	case "install":
		return cmdInstall(rest)
	case "update":
		return cmdUpdate(rest)
	case "rollback":
		return cmdRollback(rest)
	case "start", "dev", "run", "serve":
		return passthrough(rest) // go run main.go: o main.go sobe o Air em development
	case "version", "--version", "-v":
		return cmdVersion()
	case "self-update":
		return run(".", "go", "install", modulePath+"@latest")
	case "help", "-h", "--help":
		usage()
		if _, err := findRoot("."); err == nil {
			fmt.Println("\ncomandos deste projeto (go run main.go help):")
			return passthrough([]string{"help"})
		}
		return nil
	}
	return passthrough(args)
}

func krxVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "dev"
}

func cmdVersion() error {
	fmt.Println("krx", krxVersion())
	if root, err := findRoot("."); err == nil {
		m, _ := readMarker(root)
		fv := frameworkVersion(root)
		fmt.Printf("Kyrux Framework %s (%s)\n", orDash(fv), describeRef(orDash(m.Ref), m.Commit))
	}
	return nil
}

func usage() {
	fmt.Print(`krx — instalador e atalho de comandos do Kyrux Framework

uso: krx <comando> [opções]

projeto:
  new <projeto>     cria a pasta <projeto> com o framework instalado
  install           instala o framework na pasta atual (vazia)
      --react | --vue        já cria o primeiro app com páginas React ou Vue
      --app <nome>           nome desse app (padrão: web)
      --version <tag>        versão do framework (padrão: a mais nova)
      --no-git --no-npm --no-air --force
  update            atualiza core/ para a versão mais nova sem quebrar a
                    aplicação: compila e testa os apps antes e depois; se
                    algo falhar, desfaz sozinho (apps/ nunca muda)
      --dry-run              só mostra o que mudaria
      --version <tag>        versão específica
      --no-test              não roda os testes dos apps
      --keep                 não desfaz se falhar (para corrigir à mão)
      --force                ignora mudanças não commitadas
  rollback          desfaz o último update
  start             sobe o servidor = go run main.go (com Air e hot reload
                    em development); dev, run e serve são apelidos
  version           versões do krx e do framework do projeto
  self-update       atualiza o próprio krx

qualquer outro comando é repassado ao projeto (go run main.go <comando>):
  krx startapp blog [--react|--vue]    krx makemigrations    krx migrate
  krx createsuperuser                  krx seed              krx schedule:list
`)
}
