package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"kyrux/core/console"
	"kyrux/core/database"
	"kyrux/core/environment"
	"kyrux/core/seed"
)

var reGenName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// genFile cria apps/<app>/<prefix>_<nome>.go a partir de tpl (no pacote do
// app — compilado junto, sem precisar de import novo).
func genFile(app, name, prefix, tpl string) (string, error) {
	app, name = strings.ToLower(app), strings.ToLower(strings.ReplaceAll(name, "-", "_"))
	if !reGenName.MatchString(app) || !reGenName.MatchString(name) {
		return "", fmt.Errorf("nomes de app e arquivo: letras minúsculas, números e _ (ex: relatorio_mensal)")
	}
	dir := filepath.Join("apps", app)
	if _, err := os.Stat(filepath.Join(dir, "routes.go")); err != nil {
		return "", fmt.Errorf("app '%s' não encontrado em %s", app, dir)
	}
	path := filepath.Join(dir, prefix+"_"+name+".go")
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("%s já existe", path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data := struct{ App, Name, Cmd string }{app, name, app + ":" + strings.ReplaceAll(name, "_", "-")}
	if err := template.Must(template.New("gen").Parse(tpl)).Execute(f, data); err != nil {
		return "", err
	}
	return path, nil
}

const commandTpl = `package {{.App}}

import "kyrux/core/console"

func init() {
	console.Register(console.Command{
		Name:        "{{.Cmd}}",
		Description: "descreva o que o comando faz",
		Usage:       "{{.Cmd}} [argumento] [--opcao=valor]",
		Run: func(c *console.Context) error {
			// fw, err := c.Framework() // banco, cache, fila e e-mail do .env
			c.Info("{{.Cmd}}: argumento=%q opcao=%q", c.Arg(0), c.Flag("opcao", ""))
			return nil
		},
	})
}
`

const seederTpl = `package {{.App}}

import (
	"context"

	"kyrux/core/database"
	"kyrux/core/seed"
)

func init() {
	seed.Register("{{.Cmd}}", func(ctx context.Context, db *database.DB) error {
		// Ex.: com uma factory
		//   _, err := factory.New(func(f *factory.Faker) models.Produto {
		//       return models.Produto{Nome: f.Words(2), Preco: f.Float(5, 500, 2)}
		//   }).Count(20).CreateContext(ctx, db)
		//   return err
		return nil
	})
}
`

func runMakeCommand(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("uso: makecommand <app> <nome>")
	}
	path, err := genFile(args[0], args[1], "command", commandTpl)
	if err != nil {
		return err
	}
	fmt.Printf("Criado: %s\nRode com: go run main.go %s:%s\n", path, strings.ToLower(args[0]), strings.ReplaceAll(strings.ToLower(args[1]), "_", "-"))
	return nil
}

func runMakeSeeder(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("uso: makeseeder <app> <nome>")
	}
	path, err := genFile(args[0], args[1], "seed", seederTpl)
	if err != nil {
		return err
	}
	fmt.Printf("Criado: %s\nRode com: go run main.go seed\n", path)
	return nil
}

func runSeed(names []string) error {
	_ = environment.Load(".env")
	if environment.GetOr("DB_ENABLED", "false") != "true" {
		return fmt.Errorf("DB_ENABLED=false — banco de dados não configurado")
	}
	if len(seed.Names()) == 0 {
		fmt.Println("Nenhum seeder registrado (crie um com: go run main.go makeseeder <app> <nome>).")
		return nil
	}
	db, err := database.Open(environment.GetOr("DB_DRIVER", "postgres"), environment.Get("DB_DSN"))
	if err != nil {
		return fmt.Errorf("conectar ao banco: %w", err)
	}
	defer db.Close()
	err = seed.Run(context.Background(), db, func(n string) { fmt.Printf("  → %s\n", n) }, names...)
	if err == nil {
		fmt.Println("Seeders concluídos.")
	}
	return err
}

// printCustomCommands lista os comandos registrados pelos apps.
func printCustomCommands() {
	cmds := console.All()
	if len(cmds) == 0 {
		return
	}
	fmt.Println()
	fmt.Println("comandos do projeto:")
	for _, c := range cmds {
		fmt.Printf("  %-30s %s\n", c.Name, c.Description)
	}
}
