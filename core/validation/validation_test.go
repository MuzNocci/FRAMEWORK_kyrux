package validation

import (
	"path/filepath"
	"strings"
	"testing"

	"kyrux/core/database"

	_ "modernc.org/sqlite"
)

type cadastro struct {
	ID                int64
	Nome              string `form:"nome" validate:"required|min:3|max:10" label:"Nome"`
	Email             string `form:"email" validate:"required|email|unique:users,email,ID"`
	Senha             string `form:"senha" validate:"required|min:8|confirmed"`
	SenhaConfirmation string `form:"senha_confirmation"`
	Idade             *int   `form:"idade" validate:"nullable|integer|between:18,120"`
	CPF               string `form:"cpf" validate:"cpf"`
	Papel             string `form:"papel" validate:"in:admin,editor"`
	Termos            string `form:"termos" validate:"accepted"`
}

func setupDB(t *testing.T) {
	db, err := database.Open("sqlite", filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(); dbSource.Store(nil) })
	db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT)`)
	db.Exec(`INSERT INTO users (id, email) VALUES (1, 'ana@x.com')`)
	SetDB(func() *database.DB { return db })
}

func TestStructValido(t *testing.T) {
	setupDB(t)
	idade := 30
	c := cadastro{Nome: "Maria", Email: "maria@x.com", Senha: "12345678", SenhaConfirmation: "12345678",
		Idade: &idade, CPF: "529.982.247-25", Papel: "editor", Termos: "on"}
	if errs := Struct(&c); errs != nil {
		t.Fatalf("esperava válido: %v", errs)
	}
}

func TestStructInvalido(t *testing.T) {
	setupDB(t)
	idade := 10
	c := cadastro{Nome: "Jo", Email: "ana@x.com", Senha: "123", SenhaConfirmation: "x",
		Idade: &idade, CPF: "111.111.111-11", Papel: "root"}
	errs := Struct(&c)
	for _, campo := range []string{"nome", "email", "senha", "idade", "cpf", "papel", "termos"} {
		if !errs.Has(campo) {
			t.Errorf("faltou erro em %s: %v", campo, errs)
		}
	}
	if got := errs.First("nome"); got != "O campo Nome deve ter no mínimo 3." {
		t.Errorf("mensagem do nome = %q", got)
	}
	if !strings.Contains(errs.First("email"), "já está em uso") {
		t.Errorf("unique: %v", errs["email"])
	}
	// editando o próprio registro: unique ignora a linha do ID
	c2 := cadastro{ID: 1, Nome: "Ana", Email: "ana@x.com", Senha: "12345678", SenhaConfirmation: "12345678", Termos: "1"}
	if errs := Struct(&c2); errs.Has("email") {
		t.Errorf("unique deveria ignorar o próprio ID: %v", errs)
	}
}

func TestVazioSoFalhaEmRequired(t *testing.T) {
	type f struct {
		Apelido string `validate:"min:3|alpha"`
		Nome    string `validate:"required|min:3"`
	}
	errs := Struct(f{})
	if errs.Has("apelido") {
		t.Errorf("campo vazio sem required não deve falhar: %v", errs)
	}
	if len(errs["nome"]) != 1 {
		t.Errorf("required deve parar no primeiro erro: %v", errs["nome"])
	}
}

func TestMapERegrasDiversas(t *testing.T) {
	data := map[string]any{
		"site": "https://kyrux.dev", "uuid": "not-uuid", "inicio": "2026-01-10", "fim": "2026-01-05",
		"qtd": "15", "cnpj": "11.222.333/0001-81", "slug": "ok_slug-1", "tipo": "pj", "doc": "",
	}
	errs := Map(data, map[string]string{
		"site":   "url",
		"uuid":   "uuid",
		"fim":    "date|after:inicio",
		"qtd":    "numeric|max:10",
		"cnpj":   "cnpj",
		"slug":   "alpha_dash",
		"doc":    "required_if:tipo,pj",
		"codigo": "regex:^[A-Z]{2},[0-9]+$",
	})
	for _, k := range []string{"uuid", "fim", "qtd", "doc"} {
		if !errs.Has(k) {
			t.Errorf("faltou erro em %s", k)
		}
	}
	for _, k := range []string{"site", "cnpj", "slug", "codigo"} {
		if errs.Has(k) {
			t.Errorf("erro indevido em %s: %v", k, errs[k])
		}
	}
}

func TestRegraPropriaEUniqueSemBanco(t *testing.T) {
	Register("cep", func(f Field) bool { return len(onlyDigits(f.String())) == 8 }, "O campo :field deve ser um CEP válido.")
	errs := Map(map[string]any{"cep": "123"}, map[string]string{"cep": "cep"})
	if errs.First("cep") != "O campo Cep deve ser um CEP válido." {
		t.Fatalf("regra própria: %v", errs)
	}
	dbSource.Store(nil)
	if errs := Map(map[string]any{"e": "a@b.co"}, map[string]string{"e": "unique:users,email"}); !errs.Has("e") {
		t.Fatal("unique sem banco configurado não pode aprovar")
	}
}

func TestTradutor(t *testing.T) {
	SetTranslator(func(lang, key string) (string, bool) {
		if lang != "en" {
			return "", false
		}
		m := map[string]string{"validation.required": "The :field field is required.", "validation.attributes.nome": "name"}
		s, ok := m[key]
		return s, ok
	})
	defer SetTranslator(nil)
	if got := MapLang("en", map[string]any{}, map[string]string{"nome": "required"}).First("nome"); got != "The name field is required." {
		t.Fatal(got)
	}
	if got := Map(map[string]any{}, map[string]string{"nome": "required"}).First("nome"); got == "The name field is required." {
		t.Fatal("sem idioma não devia traduzir")
	}
}
