// Package httpclient é um cliente HTTP para consumir APIs externas: URL
// base, timeout, cabeçalhos fixos, token, retries com backoff e JSON.
//
//	api := httpclient.New(httpclient.Options{
//	    BaseURL: "https://api.exemplo.com/v1",
//	    Timeout: 10 * time.Second,
//	    Token:   os.Getenv("EXEMPLO_TOKEN"),
//	    Retries: 2,
//	})
//
//	var u Usuario
//	err := api.GetJSON(ctx, "/usuarios/7", &u)
//	err = api.PostJSON(ctx, "/usuarios", novo, &u)
//
//	resp, err := api.R().Query("pagina", "2").Header("X-Trace", id).Get(ctx, "/pedidos")
//	if err == nil && resp.OK() { ... resp.JSON(&lista) }
//
// Clientes nomeados vêm do .env (HTTP_<NOME>_URL, _TIMEOUT, _TOKEN,
// _RETRIES) e são abertos com httpclient.Use("pagamentos").
//
// Retry: erro de rede, 429 e 5xx são tentados de novo, com espera
// exponencial (Backoff, 2×Backoff, 4×Backoff…, respeitando Retry-After),
// mas só em métodos idempotentes (GET, HEAD, OPTIONS, PUT, DELETE) — POST e
// PATCH só com RetryAll, porque repetir uma cobrança pode cobrar duas vezes.
//
// Respostas 4xx/5xx NÃO são erro em Do/Get/Post: confira resp.OK() ou use
// resp.Err(). Os atalhos *JSON devolvem *StatusError nesses casos.
package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Options configura um Client. Zeros viram os padrões.
type Options struct {
	BaseURL   string
	Timeout   time.Duration // por tentativa; padrão 30s
	Headers   map[string]string
	Token     string // Authorization: Bearer <Token>
	Retries   int    // tentativas extras; 0 = nenhuma
	Backoff   time.Duration
	RetryAll  bool  // também repete POST/PATCH
	MaxBody   int64 // limite do corpo lido; padrão 10 MiB
	Transport http.RoundTripper
	UserAgent string
}

// Client é seguro para uso concorrente.
type Client struct {
	opt  Options
	http *http.Client
}

func New(opt Options) *Client {
	if opt.Timeout <= 0 {
		opt.Timeout = 30 * time.Second
	}
	if opt.Backoff <= 0 {
		opt.Backoff = 200 * time.Millisecond
	}
	if opt.MaxBody <= 0 {
		opt.MaxBody = 10 << 20
	}
	if opt.UserAgent == "" {
		opt.UserAgent = "kyrux-httpclient"
	}
	opt.BaseURL = strings.TrimRight(opt.BaseURL, "/")
	return &Client{opt: opt, http: &http.Client{Transport: opt.Transport}}
}

// Response é a resposta já lida.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	URL    string
}

func (r *Response) OK() bool         { return r.Status >= 200 && r.Status < 300 }
func (r *Response) String() string   { return string(r.Body) }
func (r *Response) JSON(v any) error { return json.Unmarshal(r.Body, v) }

// Err devolve *StatusError quando o status é 4xx/5xx.
func (r *Response) Err() error {
	if r.Status >= 400 {
		return &StatusError{Status: r.Status, URL: r.URL, Body: r.Body}
	}
	return nil
}

// StatusError: a API respondeu com erro.
type StatusError struct {
	Status int
	URL    string
	Body   []byte
}

func (e *StatusError) Error() string {
	b := string(e.Body)
	if len(b) > 200 {
		b = b[:200] + "…"
	}
	return fmt.Sprintf("httpclient: %s respondeu %d: %s", e.URL, e.Status, b)
}

// ErrBodyTooLarge: a resposta passou de MaxBody.
var ErrBodyTooLarge = errors.New("httpclient: resposta maior que o limite (MaxBody)")

// Request monta uma requisição.
type Request struct {
	c       *Client
	headers http.Header
	query   url.Values
	body    []byte
	ctype   string
	err     error
}

// R começa uma requisição com cabeçalhos/query próprios.
func (c *Client) R() *Request {
	return &Request{c: c, headers: http.Header{}, query: url.Values{}}
}

func (r *Request) Header(k, v string) *Request { r.headers.Set(k, v); return r }
func (r *Request) Query(k, v string) *Request  { r.query.Add(k, v); return r }

// JSON define o corpo como JSON.
func (r *Request) JSON(v any) *Request {
	b, err := json.Marshal(v)
	if err != nil {
		r.err = fmt.Errorf("httpclient: corpo JSON: %w", err)
	}
	r.body, r.ctype = b, "application/json"
	return r
}

// Form define o corpo como application/x-www-form-urlencoded.
func (r *Request) Form(v url.Values) *Request {
	r.body, r.ctype = []byte(v.Encode()), "application/x-www-form-urlencoded"
	return r
}

// Body define um corpo bruto.
func (r *Request) Body(b []byte, contentType string) *Request {
	r.body, r.ctype = b, contentType
	return r
}

func (r *Request) Get(ctx context.Context, path string) (*Response, error) {
	return r.Do(ctx, http.MethodGet, path)
}
func (r *Request) Post(ctx context.Context, path string) (*Response, error) {
	return r.Do(ctx, http.MethodPost, path)
}
func (r *Request) Put(ctx context.Context, path string) (*Response, error) {
	return r.Do(ctx, http.MethodPut, path)
}
func (r *Request) Patch(ctx context.Context, path string) (*Response, error) {
	return r.Do(ctx, http.MethodPatch, path)
}
func (r *Request) Delete(ctx context.Context, path string) (*Response, error) {
	return r.Do(ctx, http.MethodDelete, path)
}

func (c *Client) url(path string, q url.Values) (string, error) {
	u := path
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		if c.opt.BaseURL == "" {
			return "", fmt.Errorf("httpclient: caminho relativo %q sem BaseURL", path)
		}
		u = c.opt.BaseURL + "/" + strings.TrimLeft(path, "/")
	}
	if len(q) > 0 {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + q.Encode()
	}
	return u, nil
}

func idempotent(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

func retryable(status int) bool { return status == 429 || status >= 500 }

// Do executa com retries.
func (r *Request) Do(ctx context.Context, method, path string) (*Response, error) {
	if r.err != nil {
		return nil, r.err
	}
	c := r.c
	u, err := c.url(path, r.query)
	if err != nil {
		return nil, err
	}
	canRetry := idempotent(method) || c.opt.RetryAll
	var last error
	var resp *Response
	for attempt := 0; ; attempt++ {
		resp, last = r.once(ctx, method, u)
		retry := canRetry && attempt < c.opt.Retries && ctx.Err() == nil &&
			(last != nil && !errors.Is(last, ErrBodyTooLarge) || last == nil && retryable(resp.Status))
		if !retry {
			return resp, last
		}
		wait := c.opt.Backoff << attempt
		wait += time.Duration(rand.Int64N(int64(wait)/4 + 1)) // jitter
		if resp != nil {
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
				wait = min(time.Duration(s)*time.Second, time.Minute)
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return resp, ctx.Err()
		case <-t.C:
		}
	}
}

func (r *Request) once(ctx context.Context, method, u string) (*Response, error) {
	c := r.c
	ctx, cancel := context.WithTimeout(ctx, c.opt.Timeout)
	defer cancel()
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.opt.UserAgent)
	req.Header.Set("Accept", "application/json, */*;q=0.5")
	for k, v := range c.opt.Headers {
		req.Header.Set(k, v)
	}
	if c.opt.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.opt.Token)
	}
	if r.ctype != "" {
		req.Header.Set("Content-Type", r.ctype)
	}
	for k, vs := range r.headers {
		req.Header[k] = vs
	}
	hr, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer hr.Body.Close()
	b, err := io.ReadAll(io.LimitReader(hr.Body, c.opt.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > c.opt.MaxBody {
		return nil, ErrBodyTooLarge
	}
	return &Response{Status: hr.StatusCode, Header: hr.Header, Body: b, URL: u}, nil
}

// Atalhos.

func (c *Client) Get(ctx context.Context, path string) (*Response, error) {
	return c.R().Get(ctx, path)
}
func (c *Client) Delete(ctx context.Context, path string) (*Response, error) {
	return c.R().Delete(ctx, path)
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	r := c.R()
	if in != nil {
		r.JSON(in)
	}
	resp, err := r.Do(ctx, method, path)
	if err != nil {
		return err
	}
	if err := resp.Err(); err != nil {
		return err
	}
	if out == nil || len(resp.Body) == 0 {
		return nil
	}
	if err := resp.JSON(out); err != nil {
		return fmt.Errorf("httpclient: resposta de %s não é o JSON esperado: %w", resp.URL, err)
	}
	return nil
}

// GetJSON faz GET e decodifica a resposta em out.
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, nil, out)
}

// PostJSON envia in como JSON e decodifica a resposta em out (nil ignora).
func (c *Client) PostJSON(ctx context.Context, path string, in, out any) error {
	return c.doJSON(ctx, http.MethodPost, path, in, out)
}
func (c *Client) PutJSON(ctx context.Context, path string, in, out any) error {
	return c.doJSON(ctx, http.MethodPut, path, in, out)
}
func (c *Client) PatchJSON(ctx context.Context, path string, in, out any) error {
	return c.doJSON(ctx, http.MethodPatch, path, in, out)
}
func (c *Client) DeleteJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodDelete, path, nil, out)
}
