package cli

import (
	"errors"
	"os"
	"os/exec"
)

// krxModule é a CLI que sabe atualizar o framework (cmd/krx no repositório).
const krxModule = "github.com/MuzNocci/FRAMEWORK_kyrux/cmd/krx"

// runKrx executa "krx <command> args": update e rollback ficam num lugar só
// (cmd/krx). Usa o krx instalado; sem ele, roda direto do GitHub com
// "go run <módulo>@latest" — nada é instalado.
func runKrx(command string, args []string) error {
	var cmd *exec.Cmd
	if p, err := exec.LookPath("krx"); err == nil {
		cmd = exec.Command(p, append([]string{command}, args...)...)
	} else {
		version := os.Getenv("KRX_VERSION")
		if version == "" {
			version = "latest"
		}
		cmd = exec.Command("go", append([]string{"run", krxModule + "@" + version, command}, args...)...)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		os.Exit(ee.ExitCode())
	}
	return err
}
