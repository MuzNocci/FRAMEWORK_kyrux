package i18n

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"kyrux/core/router"
)

func setup(t *testing.T) {
	t.Helper()
	Reset()
	SetDefault("pt-BR")
	t.Cleanup(Reset)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "locales"), 0o755)
	os.MkdirAll(filepath.Join(dir, "apps", "loja", "locales"), 0o755)
	os.WriteFile(filepath.Join(dir, "locales", "pt-BR.json"), []byte(`{"ola":"Olá, :nome!","itens":"um item|:count itens","pedido":{"pago":"Pedido pago"},"so_pt":"só em pt"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "locales", "en.json"), []byte(`{"ola":"Hello, :nome!","itens":"{0} no items|{1} one item|[2,*] :count items"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "apps", "loja", "locales", "en.json"), []byte(`{"pedido":{"pago":"Order paid"}}`), 0o644)
	if err := Load(dir, filepath.Join(dir, "apps")); err != nil {
		t.Fatal(err)
	}
}

func TestTraducoes(t *testing.T) {
	setup(t)
	cases := []struct{ got, want string }{
		{T("en", "ola", "nome", "Ana"), "Hello, Ana!"},
		{T("pt-BR", "ola", "nome", "Ana"), "Olá, Ana!"},
		{T("en-US", "pedido.pago"), "Order paid"}, // língua base + app
		{T("en", "so_pt"), "só em pt"},            // cai no padrão
		{T("en", "nao.existe"), "nao.existe"},     // devolve a chave
		{Choice("pt-BR", "itens", 1), "um item"},
		{Choice("pt-BR", "itens", 5), "5 itens"},
		{Choice("en", "itens", 0), "no items"},
		{Choice("en", "itens", 1), "one item"},
		{Choice("en", "itens", 7), "7 items"},
		{T("pt_br", "ola", "nome", "X"), "Olá, X!"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("%d: %q, quer %q", i, c.got, c.want)
		}
	}
}

func TestDetectEMiddleware(t *testing.T) {
	setup(t)
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Accept-Language", "fr;q=0.9, en-GB;q=0.8")
	if got := Detect(r); got != "en" {
		t.Fatalf("accept-language: %q", got)
	}
	r = httptest.NewRequest("GET", "/?lang=xx", nil)
	if got := Detect(r); got != "pt-BR" {
		t.Fatalf("lang inválido: %q", got)
	}
	r = httptest.NewRequest("GET", "/?lang=en", nil)
	w := httptest.NewRecorder()
	var lang string
	ctx := &router.Context{Writer: w, Request: r}
	Middleware(func(c *router.Context) { lang = TCtx(c, "ola", "nome", "Bia") })(ctx)
	if lang != "Hello, Bia!" {
		t.Fatalf("ctx: %q", lang)
	}
	if ck := w.Result().Cookies(); len(ck) != 1 || ck[0].Value != "en" {
		t.Fatalf("cookie: %+v", ck)
	}
	r = httptest.NewRequest("GET", "/", nil)
	r.AddCookie(w.Result().Cookies()[0])
	if got := Detect(r); got != "en" {
		t.Fatalf("cookie: %q", got)
	}
}
