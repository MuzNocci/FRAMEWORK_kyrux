// Package console registra comandos de terminal do projeto — o equivalente
// aos comandos do Artisan. Registre no init de um arquivo do app:
//
//	func init() {
//	    console.Register(console.Command{
//	        Name:        "relatorio:mensal",
//	        Description: "gera o relatório do mês",
//	        Usage:       "relatorio:mensal [--mes=2026-11] [--enviar]",
//	        Run: func(c *console.Context) error {
//	            fw, err := c.Framework() // banco, fila, e-mail… do .env
//	            if err != nil { return err }
//	            mes := c.Flag("mes", time.Now().Format("2006-01"))
//	            c.Info("gerando %s", mes)
//	            return gerar(fw, mes, c.Bool("enviar"))
//	        },
//	    })
//	}
//
// E rode com: go run main.go relatorio:mensal --mes=2026-11 --enviar
//
// "go run main.go makecommand <app> <nome>" cria o esqueleto.
package console

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"

	"kyrux/core/bootstrap"
)

// Command é um comando de terminal.
type Command struct {
	Name        string // ex: "relatorio:mensal" (sem espaços)
	Description string // uma linha, mostrada na ajuda
	Usage       string // opcional: exemplo de uso com argumentos e flags
	Run         func(c *Context) error
}

var (
	mu       sync.RWMutex
	commands = map[string]Command{}
)

// Register adiciona um comando. Panic se o nome estiver vazio, tiver espaço
// ou já existir — erro de programação, deve aparecer no primeiro uso.
func Register(cmd Command) {
	if cmd.Name == "" || strings.ContainsAny(cmd.Name, " \t") || cmd.Run == nil {
		panic(fmt.Sprintf("console: comando inválido %q (nome sem espaços e Run obrigatório)", cmd.Name))
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := commands[cmd.Name]; dup {
		panic(fmt.Sprintf("console: comando %q registrado duas vezes", cmd.Name))
	}
	commands[cmd.Name] = cmd
}

// Lookup devolve o comando name.
func Lookup(name string) (Command, bool) {
	mu.RLock()
	defer mu.RUnlock()
	c, ok := commands[name]
	return c, ok
}

// All lista os comandos registrados em ordem alfabética.
func All() []Command {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Command, 0, len(commands))
	for _, c := range commands {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Run executa o comando name com args. handled=false se ele não existe.
func Run(name string, args []string) (handled bool, err error) {
	cmd, ok := Lookup(name)
	if !ok {
		return false, nil
	}
	c := newContext(args, os.Stdin, os.Stdout, os.Stderr)
	defer c.close()
	return true, cmd.Run(c)
}

// Context é o que o comando recebe: argumentos, flags, saída e o framework.
type Context struct {
	Args  []string // argumentos posicionais (sem as flags)
	flags map[string]string
	in    *bufio.Reader
	Out   io.Writer
	Err   io.Writer

	envPath string
	fw      *bootstrap.Framework
}

func newContext(args []string, in io.Reader, out, errw io.Writer) *Context {
	c := &Context{flags: map[string]string{}, in: bufio.NewReader(in), Out: out, Err: errw, envPath: ".env"}
	rest := false
	for _, a := range args {
		if rest || !strings.HasPrefix(a, "-") || a == "-" {
			c.Args = append(c.Args, a)
			continue
		}
		if a == "--" {
			rest = true
			continue
		}
		k, v, has := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !has {
			v = "true"
		}
		c.flags[k] = v
	}
	return c
}

// Arg devolve o argumento posicional i, ou "".
func (c *Context) Arg(i int) string {
	if i < 0 || i >= len(c.Args) {
		return ""
	}
	return c.Args[i]
}

// Flag devolve --name=valor, ou def.
func (c *Context) Flag(name, def string) string {
	if v, ok := c.flags[name]; ok {
		return v
	}
	return def
}

// Bool reporta se --name foi passada (e não é "false"/"0").
func (c *Context) Bool(name string) bool {
	v, ok := c.flags[name]
	return ok && v != "false" && v != "0"
}

// Framework inicia o framework com o .env (banco, cache, fila, e-mail…) na
// primeira chamada; ele é encerrado quando o comando termina.
func (c *Context) Framework() (*bootstrap.Framework, error) {
	if c.fw != nil {
		return c.fw, nil
	}
	fw, err := bootstrap.Init(c.envPath)
	if err != nil {
		return nil, err
	}
	c.fw = fw
	return fw, nil
}

func (c *Context) close() {
	if c.fw != nil {
		c.fw.Close()
	}
}

// Info, Warn e Error escrevem uma linha (Error vai para stderr).
func (c *Context) Info(format string, args ...any) { fmt.Fprintf(c.Out, format+"\n", args...) }
func (c *Context) Warn(format string, args ...any) {
	fmt.Fprintf(c.Out, "aviso: "+format+"\n", args...)
}
func (c *Context) Error(format string, args ...any) {
	fmt.Fprintf(c.Err, "erro: "+format+"\n", args...)
}

// Ask pergunta e devolve a resposta (ou def se vazia).
func (c *Context) Ask(question, def string) string {
	if def != "" {
		fmt.Fprintf(c.Out, "%s [%s]: ", question, def)
	} else {
		fmt.Fprintf(c.Out, "%s: ", question)
	}
	line, _ := c.in.ReadString('\n')
	if line = strings.TrimSpace(line); line == "" {
		return def
	}
	return line
}

// Confirm pergunta sim/não (padrão não).
func (c *Context) Confirm(question string) bool {
	switch strings.ToLower(c.Ask(question+" (s/N)", "")) {
	case "s", "sim", "y", "yes":
		return true
	}
	return false
}

// Table imprime linhas alinhadas em colunas.
func (c *Context) Table(headers []string, rows [][]string) {
	w := tabwriter.NewWriter(c.Out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, strings.Join(headers, "\t"))
	for _, r := range rows {
		fmt.Fprintln(w, strings.Join(r, "\t"))
	}
	w.Flush()
}
