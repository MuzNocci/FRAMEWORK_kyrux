package console

import (
	"bytes"
	"strings"
	"testing"
)

func TestContextArgsEFlags(t *testing.T) {
	var out bytes.Buffer
	c := newContext([]string{"a", "--mes=2026-11", "-v", "b", "--", "--literal"}, strings.NewReader("sim\n\n"), &out, &out)
	if c.Arg(0) != "a" || c.Arg(1) != "b" || c.Arg(2) != "--literal" || c.Arg(9) != "" {
		t.Fatalf("args = %v", c.Args)
	}
	if c.Flag("mes", "") != "2026-11" || !c.Bool("v") || c.Bool("x") || c.Flag("x", "pad") != "pad" {
		t.Fatalf("flags = %v", c.flags)
	}
	if !c.Confirm("continuar?") {
		t.Fatal("Confirm")
	}
	if c.Ask("nome", "padrão") != "padrão" {
		t.Fatal("Ask com default")
	}
	c.Table([]string{"A", "B"}, [][]string{{"1", "22"}})
	if !strings.Contains(out.String(), "1  22") {
		t.Fatalf("table: %q", out.String())
	}
}

func TestRegisterERun(t *testing.T) {
	ran := ""
	Register(Command{Name: "teste:cmd", Description: "d", Run: func(c *Context) error { ran = c.Arg(0); return nil }})
	if handled, err := Run("teste:cmd", []string{"x"}); !handled || err != nil || ran != "x" {
		t.Fatalf("handled=%v err=%v ran=%q", handled, err, ran)
	}
	if handled, _ := Run("nao:existe", nil); handled {
		t.Fatal("comando inexistente")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicado deveria dar panic")
		}
	}()
	Register(Command{Name: "teste:cmd", Run: func(*Context) error { return nil }})
}
