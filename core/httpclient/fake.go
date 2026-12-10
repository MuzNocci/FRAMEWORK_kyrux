package httpclient

import (
	"bytes"
	"io"
	"net/http"
	"sync"
)

// Fake é um http.RoundTripper para testes: responde por "MÉTODO /caminho"
// e guarda as requisições recebidas.
//
//	fake := httpclient.NewFake().
//	    On("GET /usuarios/7", 200, `{"id":7}`).
//	    On("POST /usuarios", 201, `{"id":8}`)
//	api := httpclient.New(httpclient.Options{BaseURL: "http://api", Transport: fake})
//	...
//	fake.Requests() // o que o código enviou
//
// Rota não cadastrada responde 404.
type Fake struct {
	mu     sync.Mutex
	routes map[string][]fakeResp
	reqs   []FakeRequest
}

type fakeResp struct {
	status int
	body   string
}

// FakeRequest é uma requisição recebida pelo Fake.
type FakeRequest struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

func NewFake() *Fake { return &Fake{routes: map[string][]fakeResp{}} }

// On cadastra uma resposta. Chamado de novo para a mesma rota, as
// respostas saem em ordem (a última se repete) — útil para testar retry.
func (f *Fake) On(route string, status int, body string) *Fake {
	f.mu.Lock()
	f.routes[route] = append(f.routes[route], fakeResp{status, body})
	f.mu.Unlock()
	return f
}

func (f *Fake) Requests() []FakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeRequest(nil), f.reqs...)
}

func (f *Fake) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.reqs = append(f.reqs, FakeRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
	resp := fakeResp{404, `{"error":"rota não cadastrada no Fake"}`}
	if list := f.routes[key]; len(list) > 0 {
		resp = list[0]
		if len(list) > 1 {
			f.routes[key] = list[1:]
		}
	}
	f.mu.Unlock()
	return &http.Response{
		StatusCode: resp.status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(resp.body)),
		Request:    r,
	}, nil
}
