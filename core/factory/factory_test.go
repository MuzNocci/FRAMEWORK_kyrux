package factory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"kyrux/core/database"
	"kyrux/core/orm"
	"kyrux/core/seed"
	"kyrux/core/validation"

	_ "modernc.org/sqlite"
)

type Cliente struct {
	ID    int64 `kyrux:"pk"`
	Nome  string
	Email string
	CPF   string
	VIP   bool
}

func openDB(t *testing.T) *database.DB {
	db, err := database.Open("sqlite", filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.Exec(`CREATE TABLE clientes (id INTEGER PRIMARY KEY, nome TEXT, email TEXT, c_p_f TEXT, cpf TEXT, v_i_p BOOLEAN, vip BOOLEAN)`)
	return db
}

func TestFactoryCreateEState(t *testing.T) {
	db := openDB(t)
	clientes := New(func(f *Faker) Cliente {
		return Cliente{Nome: f.Name(), Email: f.Email(), CPF: f.CPF()}
	})
	lista, err := clientes.Count(5).Create(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(lista) != 5 || lista[0].ID == 0 {
		t.Fatalf("create: %+v", lista)
	}
	vip, err := clientes.State(func(c *Cliente) { c.VIP = true }).CreateOne(db)
	if err != nil || !vip.VIP {
		t.Fatalf("state: %+v %v", vip, err)
	}
	if n, _ := orm.FromDB[Cliente](db).Count(); n != 6 {
		t.Fatalf("gravados = %d", n)
	}
	emails := map[string]bool{}
	for _, c := range clientes.Count(200).Make() {
		if emails[c.Email] {
			t.Fatalf("e-mail repetido: %s", c.Email)
		}
		emails[c.Email] = true
	}
}

func TestFakerDocumentosValidosEReprodutivel(t *testing.T) {
	f := NewFaker(1)
	for i := 0; i < 200; i++ {
		data := map[string]any{"cpf": f.CPF(), "cnpj": f.CNPJ(), "email": f.Email(), "uuid": f.UUID()}
		if errs := validation.Map(data, map[string]string{"cpf": "cpf", "cnpj": "cnpj", "email": "email", "uuid": "uuid"}); errs != nil {
			t.Fatalf("dados inválidos %v: %v", data, errs)
		}
	}
	a, b := NewFaker(42), NewFaker(42)
	if a.Name() != b.Name() || a.Sentence() != b.Sentence() || a.Int(1, 1000) != b.Int(1, 1000) {
		t.Fatal("mesma semente deveria dar a mesma sequência")
	}
	if n := f.Int(3, 5); n < 3 || n > 5 {
		t.Fatalf("Int fora do intervalo: %d", n)
	}
	if u := f.Username(); strings.ContainsAny(u, "áãéíóúç ") {
		t.Fatalf("username com acento/espaço: %q", u)
	}
}

func TestSeedRunOrdemEFiltro(t *testing.T) {
	db := openDB(t)
	var ordem []string
	seed.Register("teste-a", func(ctx context.Context, db *database.DB) error { ordem = append(ordem, "a"); return nil })
	seed.Register("teste-b", func(ctx context.Context, db *database.DB) error {
		ordem = append(ordem, "b")
		_, err := New(func(f *Faker) Cliente { return Cliente{Nome: f.Name()} }).Count(3).Create(db)
		return err
	})
	if err := seed.Run(context.Background(), db, nil); err != nil {
		t.Fatal(err)
	}
	if err := seed.Run(context.Background(), db, nil, "teste-b"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(ordem, "") != "abb" {
		t.Fatalf("ordem = %v", ordem)
	}
	if err := seed.Run(context.Background(), db, nil, "nao-existe"); err == nil {
		t.Fatal("seeder inexistente deveria dar erro")
	}
}
