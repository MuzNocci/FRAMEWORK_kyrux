package kyruxtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"kyrux/core/security/auth"
	"kyrux/core/security/csrf"
	"kyrux/core/security/session"
)

// Client faz requisições direto no handler (sem rede), guardando os
// cookies entre elas como um navegador. Em POST/PUT/PATCH/DELETE envia o
// token CSRF sozinho (desligue com WithoutCSRF).
type Client struct {
	t       testing.TB
	h       http.Handler
	cookies map[string]string
	headers http.Header
	csrf    bool
}

func NewClient(t testing.TB, h http.Handler) *Client {
	return &Client{t: t, h: h, cookies: map[string]string{}, headers: http.Header{}, csrf: true}
}

// WithHeader acrescenta um cabeçalho a todas as próximas requisições.
func (c *Client) WithHeader(k, v string) *Client { c.headers.Set(k, v); return c }

// WithoutCSRF deixa de enviar o token (para testar a recusa).
func (c *Client) WithoutCSRF() *Client { c.csrf = false; return c }

// Cookie devolve o valor de um cookie guardado.
func (c *Client) Cookie(name string) string { return c.cookies[name] }

// SetCookie grava um cookie no cliente.
func (c *Client) SetCookie(name, value string) { c.cookies[name] = value }

// LoginAs cria uma sessão autenticada para user no store e a coloca nos
// cookies — dispensa passar pelo formulário de login.
func (c *Client) LoginAs(store *session.Store, user *auth.User) *Client {
	c.t.Helper()
	s, err := store.NewForKey("user:" + strconv.FormatInt(user.ID, 10))
	if err != nil {
		c.t.Fatalf("kyruxtest: sessão: %v", err)
	}
	s.Set("user_id", user.ID)
	s.Set("username", user.Username)
	c.cookies[session.CookieName()] = s.ID
	return c
}

func (c *Client) Get(path string) *Response    { return c.Do("GET", path, nil, "") }
func (c *Client) Delete(path string) *Response { return c.Do("DELETE", path, nil, "") }

// PostForm envia um formulário urlencoded.
func (c *Client) PostForm(path string, v url.Values) *Response {
	return c.Do("POST", path, strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
}

// PostJSON, PutJSON e PatchJSON enviam v como JSON.
func (c *Client) PostJSON(path string, v any) *Response  { return c.sendJSON("POST", path, v) }
func (c *Client) PutJSON(path string, v any) *Response   { return c.sendJSON("PUT", path, v) }
func (c *Client) PatchJSON(path string, v any) *Response { return c.sendJSON("PATCH", path, v) }

func (c *Client) sendJSON(method, path string, v any) *Response {
	c.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("kyruxtest: JSON: %v", err)
	}
	return c.Do(method, path, bytes.NewReader(b), "application/json")
}

// Upload envia multipart com campos e arquivos (campo → nome do arquivo → conteúdo).
func (c *Client) Upload(path string, fields url.Values, files map[string]map[string][]byte) *Response {
	c.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			w.WriteField(k, v)
		}
	}
	for field, fs := range files {
		for name, data := range fs {
			fw, _ := w.CreateFormFile(field, name)
			fw.Write(data)
		}
	}
	w.Close()
	return c.Do("POST", path, &buf, w.FormDataContentType())
}

// Do executa uma requisição qualquer.
func (c *Client) Do(method, path string, body io.Reader, contentType string) *Response {
	c.t.Helper()
	req := httptest.NewRequest(method, path, body)
	for k, vs := range c.headers {
		req.Header[k] = vs
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.csrf && method != "GET" && method != "HEAD" && method != "OPTIONS" && req.Header.Get("X-CSRF-Token") == "" {
		name := csrf.CookieName()
		if c.cookies[name] == "" {
			c.cookies[name] = randHex(32)
		}
		req.Header.Set("X-CSRF-Token", csrf.SignToken(c.cookies[name]))
	}
	for k, v := range c.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	for _, ck := range rec.Result().Cookies() {
		if ck.MaxAge < 0 || ck.Value == "" {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck.Value
		}
	}
	return &Response{t: c.t, Recorder: rec, method: method, path: path}
}

// Response embrulha a resposta com asserções encadeáveis.
type Response struct {
	Recorder     *httptest.ResponseRecorder
	t            testing.TB
	method, path string
}

func (r *Response) where() string { return r.method + " " + r.path }

func (r *Response) Body() string        { return r.Recorder.Body.String() }
func (r *Response) Status() int         { return r.Recorder.Code }
func (r *Response) Header() http.Header { return r.Recorder.Header() }

// AssertStatus confere o status.
func (r *Response) AssertStatus(code int) *Response {
	r.t.Helper()
	if r.Recorder.Code != code {
		r.t.Fatalf("%s: status %d, esperado %d\n%s", r.where(), r.Recorder.Code, code, trim(r.Body()))
	}
	return r
}

func (r *Response) AssertOK() *Response           { r.t.Helper(); return r.AssertStatus(200) }
func (r *Response) AssertCreated() *Response      { r.t.Helper(); return r.AssertStatus(201) }
func (r *Response) AssertNotFound() *Response     { r.t.Helper(); return r.AssertStatus(404) }
func (r *Response) AssertForbidden() *Response    { r.t.Helper(); return r.AssertStatus(403) }
func (r *Response) AssertUnauthorized() *Response { r.t.Helper(); return r.AssertStatus(401) }

// AssertRedirect confere 3xx e o Location (vazio aceita qualquer destino).
func (r *Response) AssertRedirect(to string) *Response {
	r.t.Helper()
	if r.Recorder.Code < 300 || r.Recorder.Code > 399 {
		r.t.Fatalf("%s: status %d, esperado redirecionamento\n%s", r.where(), r.Recorder.Code, trim(r.Body()))
	}
	if loc := r.Recorder.Header().Get("Location"); to != "" && loc != to {
		r.t.Fatalf("%s: redireciona para %q, esperado %q", r.where(), loc, to)
	}
	return r
}

// AssertSee confere que o corpo contém cada texto.
func (r *Response) AssertSee(texts ...string) *Response {
	r.t.Helper()
	for _, s := range texts {
		if !strings.Contains(r.Body(), s) {
			r.t.Fatalf("%s: corpo não contém %q\n%s", r.where(), s, trim(r.Body()))
		}
	}
	return r
}

// AssertDontSee confere que o corpo não contém nenhum dos textos.
func (r *Response) AssertDontSee(texts ...string) *Response {
	r.t.Helper()
	for _, s := range texts {
		if strings.Contains(r.Body(), s) {
			r.t.Fatalf("%s: corpo contém %q", r.where(), s)
		}
	}
	return r
}

// AssertHeader confere um cabeçalho.
func (r *Response) AssertHeader(k, v string) *Response {
	r.t.Helper()
	if got := r.Recorder.Header().Get(k); got != v {
		r.t.Fatalf("%s: cabeçalho %s = %q, esperado %q", r.where(), k, got, v)
	}
	return r
}

// JSON decodifica o corpo em v (falha o teste se não for JSON).
func (r *Response) JSON(v any) *Response {
	r.t.Helper()
	if err := json.Unmarshal(r.Recorder.Body.Bytes(), v); err != nil {
		r.t.Fatalf("%s: corpo não é JSON: %v\n%s", r.where(), err, trim(r.Body()))
	}
	return r
}

// AssertJSON confere um valor no JSON pelo caminho com pontos
// ("dados.0.nome"). Números são comparados pelo texto: 7 == 7.0.
func (r *Response) AssertJSON(path string, want any) *Response {
	r.t.Helper()
	var doc any
	r.JSON(&doc)
	got, ok := dig(doc, path)
	if !ok {
		r.t.Fatalf("%s: JSON sem o caminho %q\n%s", r.where(), path, trim(r.Body()))
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		r.t.Fatalf("%s: JSON %s = %v, esperado %v", r.where(), path, got, want)
	}
	return r
}

func dig(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	for _, p := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			var ok bool
			if v, ok = x[p]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

func trim(s string) string {
	if len(s) > 500 {
		return s[:500] + "…"
	}
	return s
}
