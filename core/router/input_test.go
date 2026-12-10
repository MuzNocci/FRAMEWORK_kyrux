package router

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type perfilForm struct {
	Nome     string    `form:"nome" validate:"required|min:3" label:"Nome"`
	Idade    int       `form:"idade" validate:"required|between:18,99"`
	Altura   *float64  `form:"altura"`
	Ativo    bool      `form:"ativo"`
	Tags     []string  `form:"tags"`
	Nasc     time.Time `form:"nasc"`
	Ignorado string    `form:"-"`
}

func newCtx(req *http.Request) *Context {
	return &Context{Writer: httptest.NewRecorder(), Request: req}
}

func TestBindFormEValidate(t *testing.T) {
	form := url.Values{"nome": {"Maria"}, "idade": {"30"}, "altura": {"1,70"}, "ativo": {"on"},
		"tags": {"a", "b"}, "nasc": {"1995-03-02"}, "Ignorado": {"x"}}
	req := httptest.NewRequest("POST", "/?extra=1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := newCtx(req)
	var f perfilForm
	if errs := c.Validate(&f); errs != nil {
		t.Fatalf("erros: %v", errs)
	}
	if f.Nome != "Maria" || f.Idade != 30 || f.Altura == nil || *f.Altura != 1.7 || !f.Ativo ||
		len(f.Tags) != 2 || f.Nasc.Year() != 1995 || f.Ignorado != "" {
		t.Fatalf("bind: %+v", f)
	}
	if c.Form("nome") != "Maria" || c.Input("extra") != "1" || !c.Has("idade") || c.Has("nada") {
		t.Fatal("Form/Input/Has")
	}
}

func TestValidateErroDeConversaoNoCampo(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader("nome=Jo&idade=abc"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var f perfilForm
	errs := newCtx(req).Validate(&f)
	if !errs.Has("idade") || !errs.Has("nome") || errs.Has("_body") {
		t.Fatalf("erros = %v", errs)
	}
}

func TestBindJSONEInput(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"nome":"Ana","idade":40,"ativo":true}`))
	req.Header.Set("Content-Type", "application/json")
	c := newCtx(req)
	if c.Input("idade") != "40" || c.Input("nome") != "Ana" {
		t.Fatalf("Input JSON: %q %q", c.Input("idade"), c.Input("nome"))
	}
	var f struct {
		Nome  string `json:"nome" validate:"required"`
		Idade int    `json:"idade"`
	}
	if errs := c.Validate(&f); errs != nil || f.Idade != 40 {
		t.Fatalf("bind JSON depois de Input: %+v %v", f, errs)
	}
	bad := httptest.NewRequest("POST", "/", strings.NewReader(`{quebrado`))
	bad.Header.Set("Content-Type", "application/json")
	if errs := newCtx(bad).Validate(&f); !errs.Has("_body") {
		t.Fatalf("JSON inválido: %v", errs)
	}
}

func TestUploadESafeFilename(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	w.WriteField("titulo", "Foto")
	fw, _ := w.CreateFormFile("arquivo", "../../etc/minha foto.png")
	fw.Write([]byte("PNGDATA"))
	w.Close()
	req := httptest.NewRequest("POST", "/", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	c := newCtx(req)
	fh, err := c.File("arquivo")
	if err != nil {
		t.Fatal(err)
	}
	if c.Form("titulo") != "Foto" || len(c.Files("arquivo")) != 1 {
		t.Fatal("form multipart")
	}
	name := SafeFilename(fh.Filename)
	if name != "minha_foto.png" {
		t.Fatalf("SafeFilename = %q", name)
	}
	dst := filepath.Join(t.TempDir(), "up", name)
	if err := c.SaveFile(fh, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "PNGDATA" {
		t.Fatalf("conteúdo salvo = %q", b)
	}
	if _, err := c.File("outro"); err != ErrNoFile {
		t.Fatalf("campo ausente: %v", err)
	}
}

func TestGroupPrefixoEMiddlewares(t *testing.T) {
	r := New()
	var seq []string
	mw := func(tag string) MiddlewareFunc {
		return func(next HandlerFunc) HandlerFunc {
			return func(c *Context) { seq = append(seq, tag); next(c) }
		}
	}
	Include(r, []URLPattern{Group("/api/v1", []URLPattern{
		Get("/ping/", func(c *Context) { seq = append(seq, "view"); c.JSON(200, nil) }, "grp_ping"),
		Group("admin", []URLPattern{
			Get("/stats/", func(c *Context) { seq = append(seq, "stats"); c.JSON(200, nil) }, "grp_stats"),
		}, mw("admin")),
	}, mw("api"), mw("auth"))})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/admin/stats/", nil))
	if w.Code != 200 || strings.Join(seq, ",") != "api,auth,admin,stats" {
		t.Fatalf("status %d, ordem %v", w.Code, seq)
	}
	if Resolve("grp_ping") != "/api/v1/ping/" {
		t.Fatalf("Resolve = %q", Resolve("grp_ping"))
	}
	if got := joinPrefix("api.site.com/v1", "/x/"); got != "api.site.com/v1/x/" {
		t.Fatalf("prefixo com domínio = %q", got)
	}
}
