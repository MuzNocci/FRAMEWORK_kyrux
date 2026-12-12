package inertia

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kyrux/core/render"
	"kyrux/core/router"
	"kyrux/core/security/csrf"
)

const rootView = `<!DOCTYPE html><html><head><title>{{ .page.Component }}</title></head><body>{{ .inertia }}</body></html>`

// setup cria apps/painel/templates/app.html num diretório temporário e um
// adaptador com versão fixa.
func setup(t *testing.T) *Inertia {
	t.Helper()
	t.Setenv("SECRET_KEY", "chave-de-teste-do-inertia-com-32-chars!")
	dir := t.TempDir()
	tpl := filepath.Join(dir, "painel", "templates")
	if err := os.MkdirAll(tpl, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tpl, "app.html"), []byte(rootView), 0o644); err != nil {
		t.Fatal(err)
	}
	old := render.AppsDir
	render.AppsDir = dir
	t.Cleanup(func() { render.AppsDir = old })
	// cada teste usa um nome de app novo para não pegar o Renderer em cache
	app := "painel"
	return New(Config{App: app, Version: "v1"})
}

func do(h router.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h(&router.Context{Writer: rec, Request: req})
	return rec
}

func inertiaReq(method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("X-Inertia", "true")
	r.Header.Set("X-Inertia-Version", "v1")
	return r
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) page {
	t.Helper()
	var p page
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("JSON inválido: %v\n%s", err, rec.Body.String())
	}
	return p
}

func TestPrimeiraVisitaHTMLComPagina(t *testing.T) {
	in := setup(t)
	rec := do(func(ctx *router.Context) {
		in.Render(ctx, "Dashboard", Props{"nome": "</script><script>alert(1)</script>"})
	}, httptest.NewRequest("GET", "/painel/", nil))

	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("status %d, content-type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(body, `<script data-page="app" type="application/json">`) || !strings.Contains(body, `<div id="app"></div>`) {
		t.Fatalf("elemento raiz ausente:\n%s", body)
	}
	if strings.Contains(body, "</script><script>alert") {
		t.Fatal("a prop fechou o <script> — JSON sem escape")
	}
	if !strings.Contains(body, "<title>Dashboard</title>") {
		t.Fatal("RootView não recebeu .page")
	}
	if !strings.Contains(rec.Header().Get("Vary"), "X-Inertia") {
		t.Fatal("falta Vary: X-Inertia")
	}
	// o JSON embutido decodifica para a página certa
	start := strings.Index(body, `type="application/json">`) + len(`type="application/json">`)
	end := strings.Index(body[start:], "</script>")
	var p page
	if err := json.Unmarshal([]byte(body[start:start+end]), &p); err != nil {
		t.Fatal(err)
	}
	if p.Component != "Dashboard" || p.Version != "v1" || p.URL != "/painel/" || p.Props["nome"] != "</script><script>alert(1)</script>" {
		t.Fatalf("página = %+v", p)
	}
	if _, ok := p.Props["errors"]; !ok {
		t.Fatal("toda página recebe props.errors")
	}
}

func TestNavegacaoInertiaDevolveJSON(t *testing.T) {
	in := setup(t)
	in.Share(func(*router.Context) Props { return Props{"app": "Kyrux", "nome": "compartilhado"} })
	rec := do(func(ctx *router.Context) {
		in.Render(ctx, "Pedidos/Index", Props{"nome": "da rota"})
	}, inertiaReq("GET", "/painel/pedidos/?p=2"))

	if rec.Header().Get("X-Inertia") != "true" || !strings.Contains(rec.Header().Get("Content-Type"), "json") {
		t.Fatalf("cabeçalhos: %v", rec.Header())
	}
	p := decode(t, rec)
	if p.Component != "Pedidos/Index" || p.URL != "/painel/pedidos/?p=2" {
		t.Fatalf("página = %+v", p)
	}
	if p.Props["app"] != "Kyrux" || p.Props["nome"] != "da rota" {
		t.Fatalf("props compartilhadas/da rota erradas: %v", p.Props)
	}
}

func TestRecargaParcial(t *testing.T) {
	in := setup(t)
	var chamadas atomic.Int32
	handler := func(ctx *router.Context) {
		in.Render(ctx, "Dashboard", Props{
			"a":      1,
			"lenta":  func() any { chamadas.Add(1); return "x" },
			"extra":  Optional(func() any { return "só quando pedida" }),
			"sempre": Always("ok"),
		})
	}

	// visita completa: Optional fica de fora, função comum é chamada
	p := decode(t, do(handler, inertiaReq("GET", "/")))
	if _, ok := p.Props["extra"]; ok {
		t.Fatal("Optional não pode ir na visita completa")
	}
	if p.Props["lenta"] != "x" || chamadas.Load() != 1 {
		t.Fatal("função comum devia ser chamada na visita completa")
	}

	// parcial pedindo só "a": "lenta" não é chamada; Always e errors vão
	r := inertiaReq("GET", "/")
	r.Header.Set("X-Inertia-Partial-Component", "Dashboard")
	r.Header.Set("X-Inertia-Partial-Data", "a")
	p = decode(t, do(handler, r))
	if chamadas.Load() != 1 {
		t.Fatal("prop fora da recarga parcial não pode ser calculada")
	}
	if p.Props["a"] != float64(1) || p.Props["sempre"] != "ok" || p.Props["errors"] == nil {
		t.Fatalf("props = %v", p.Props)
	}
	if _, ok := p.Props["lenta"]; ok {
		t.Fatal("lenta não foi pedida")
	}

	// parcial pedindo a Optional
	r = inertiaReq("GET", "/")
	r.Header.Set("X-Inertia-Partial-Component", "Dashboard")
	r.Header.Set("X-Inertia-Partial-Data", "extra")
	p = decode(t, do(handler, r))
	if p.Props["extra"] != "só quando pedida" {
		t.Fatalf("Optional pedida devia vir: %v", p.Props)
	}

	// except
	r = inertiaReq("GET", "/")
	r.Header.Set("X-Inertia-Partial-Component", "Dashboard")
	r.Header.Set("X-Inertia-Partial-Except", "lenta")
	p = decode(t, do(handler, r))
	if _, ok := p.Props["lenta"]; ok || p.Props["a"] == nil {
		t.Fatalf("except errado: %v", p.Props)
	}

	// componente diferente: recarga parcial ignorada (página inteira)
	r = inertiaReq("GET", "/")
	r.Header.Set("X-Inertia-Partial-Component", "Outro")
	r.Header.Set("X-Inertia-Partial-Data", "a")
	p = decode(t, do(handler, r))
	if p.Props["lenta"] == nil {
		t.Fatal("componente diferente devia receber a página inteira")
	}
}

func TestPropsParallelRodamJuntas(t *testing.T) {
	in := setup(t)
	lenta := func(v string) any {
		return Parallel(func(context.Context) (any, error) { time.Sleep(60 * time.Millisecond); return v, nil })
	}
	start := time.Now()
	p := decode(t, do(func(ctx *router.Context) {
		in.Render(ctx, "D", Props{"a": lenta("1"), "b": lenta("2"), "c": lenta("3")})
	}, inertiaReq("GET", "/")))
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Fatalf("3 props de 60ms em paralelo levaram %v", d)
	}
	if p.Props["a"] != "1" || p.Props["b"] != "2" || p.Props["c"] != "3" {
		t.Fatalf("props = %v", p.Props)
	}
}

func TestVersaoDiferenteDa409(t *testing.T) {
	in := setup(t)
	r := inertiaReq("GET", "/painel/x/")
	r.Header.Set("X-Inertia-Version", "antiga")
	rec := do(in.Middleware(func(ctx *router.Context) { t.Fatal("handler não devia rodar") }), r)
	if rec.Code != http.StatusConflict || rec.Header().Get("X-Inertia-Location") != "/painel/x/" {
		t.Fatalf("status %d, location %q", rec.Code, rec.Header().Get("X-Inertia-Location"))
	}
}

func TestMiddlewareTroca302Por303(t *testing.T) {
	in := setup(t)
	h := in.Middleware(func(ctx *router.Context) {
		http.Redirect(ctx.Writer, ctx.Request, "/painel/", http.StatusFound)
	})
	if rec := do(h, inertiaReq("PUT", "/painel/1/")); rec.Code != http.StatusSeeOther {
		t.Fatalf("PUT Inertia: status %d, quer 303", rec.Code)
	}
	if rec := do(h, httptest.NewRequest("PUT", "/painel/1/", nil)); rec.Code != http.StatusFound {
		t.Fatalf("PUT sem Inertia não muda: status %d", rec.Code)
	}
}

func TestRedirectBackELocation(t *testing.T) {
	setup(t)
	rec := do(func(ctx *router.Context) { Redirect(ctx, "/x/") }, httptest.NewRequest("POST", "/", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Redirect após POST: %d", rec.Code)
	}
	r := httptest.NewRequest("POST", "http://example.com/form/", nil)
	r.Header.Set("Referer", "http://example.com/painel/contato/?a=1")
	rec = do(func(ctx *router.Context) { Back(ctx, "/fallback/") }, r)
	if rec.Header().Get("Location") != "/painel/contato/?a=1" {
		t.Fatalf("Back: %q", rec.Header().Get("Location"))
	}
	r = httptest.NewRequest("POST", "http://example.com/form/", nil)
	r.Header.Set("Referer", "http://malicioso.com/x")
	rec = do(func(ctx *router.Context) { Back(ctx, "/fallback/") }, r)
	if rec.Header().Get("Location") != "/fallback/" {
		t.Fatalf("Back com Referer de outro site devia usar o fallback: %q", rec.Header().Get("Location"))
	}
	rec = do(func(ctx *router.Context) { Location(ctx, "https://externo.com/") }, inertiaReq("GET", "/"))
	if rec.Code != 409 || rec.Header().Get("X-Inertia-Location") != "https://externo.com/" {
		t.Fatalf("Location Inertia: %d %v", rec.Code, rec.Header())
	}
}

func TestErrosEFlashPorCookieAssinado(t *testing.T) {
	in := setup(t)
	// 1) POST inválido: guarda erros e flash, volta
	r := httptest.NewRequest("POST", "http://example.com/painel/contato/", nil)
	r.Header.Set("Referer", "http://example.com/painel/contato/")
	rec := do(func(ctx *router.Context) {
		Flash(ctx, "aviso", "confira os campos")
		BackWithErrors(ctx, map[string][]string{"email": {"e-mail inválido", "outra"}}, "/")
	}, r)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d", rec.Code)
	}
	var flash *http.Cookie
	n := 0
	for _, c := range rec.Result().Cookies() {
		if c.Name == flashCookieName() {
			flash = c
			n++
		}
	}
	if flash == nil || n != 1 {
		t.Fatalf("esperava 1 cookie de flash, veio %d", n)
	}

	// 2) GET seguinte com o cookie: props.errors e page.flash; cookie apagado
	g := inertiaReq("GET", "/painel/contato/")
	g.AddCookie(flash)
	rec = do(func(ctx *router.Context) { in.Render(ctx, "Contato", nil) }, g)
	p := decode(t, rec)
	errs, _ := p.Props["errors"].(map[string]any)
	if errs["email"] != "e-mail inválido" || p.Flash["aviso"] != "confira os campos" {
		t.Fatalf("props = %v, flash = %v", p.Props, p.Flash)
	}
	if _, ok := p.Props["flash"]; ok {
		t.Fatal("flash deve ir em page.flash, não nas props")
	}
	apagado := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == flashCookieName() && c.MaxAge < 0 {
			apagado = true
		}
	}
	if !apagado {
		t.Fatal("o cookie de flash devia ser apagado depois de lido")
	}

	// 3) cookie adulterado: ignorado
	g = inertiaReq("GET", "/")
	g.AddCookie(&http.Cookie{Name: flashCookieName(), Value: flash.Value[:len(flash.Value)-2] + "xx"})
	p = decode(t, do(func(ctx *router.Context) { in.Render(ctx, "Contato", nil) }, g))
	if errs, _ := p.Props["errors"].(map[string]any); len(errs) != 0 {
		t.Fatalf("cookie adulterado não pode valer: %v", errs)
	}
}

func TestCookieXSRFComMiddlewareCSRF(t *testing.T) {
	in := setup(t)
	csrf.SetSecret("uma-chave-de-teste-com-32-caracteres!!")
	h := csrf.Middleware(func(ctx *router.Context) { in.Render(ctx, "D", nil) })
	rec := do(h, inertiaReq("GET", "/"))
	var xsrf, raw *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case csrf.XSRFCookieName:
			xsrf = c
		case csrf.CookieName():
			raw = c
		}
	}
	if xsrf == nil || raw == nil || xsrf.HttpOnly {
		t.Fatalf("esperava XSRF-TOKEN legível e o cookie CSRF: %v", rec.Result().Cookies())
	}
	if xsrf.Value != csrf.SignToken(raw.Value) {
		t.Fatal("XSRF-TOKEN deve ser o token assinado")
	}

	// POST com o cabeçalho X-XSRF-TOKEN (como o cliente do Inertia faz) passa
	post := httptest.NewRequest("POST", "/", nil)
	post.AddCookie(raw)
	post.Header.Set("X-XSRF-TOKEN", xsrf.Value)
	ok := false
	csrf.Middleware(func(*router.Context) { ok = true })(&router.Context{Writer: httptest.NewRecorder(), Request: post})
	if !ok {
		t.Fatal("POST com X-XSRF-TOKEN válido devia passar")
	}
}

func BenchmarkRenderJSON(b *testing.B) {
	b.Setenv("SECRET_KEY", "chave-de-teste-do-inertia-com-32-chars!")
	in := New(Config{App: "painel", Version: "v1"})
	props := Props{"pedidos": []int{1, 2, 3}, "nome": "x"}
	req := inertiaReq("GET", "/painel/")
	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		in.Render(&router.Context{Writer: rec, Request: req}, "Dashboard", props)
	}
}
