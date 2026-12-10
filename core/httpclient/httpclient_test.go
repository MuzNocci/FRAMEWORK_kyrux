package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"kyrux/core/environment"
)

func TestJSONECabecalhos(t *testing.T) {
	fake := NewFake().On("POST /v1/usuarios", 201, `{"id":8,"nome":"Ana"}`).On("GET /v1/x", 422, `{"erro":"campo"}`)
	c := New(Options{BaseURL: "http://api/v1/", Token: "tk", Headers: map[string]string{"X-App": "k"}, Transport: fake})
	var out struct {
		ID   int
		Nome string
	}
	if err := c.PostJSON(context.Background(), "usuarios", map[string]string{"nome": "Ana"}, &out); err != nil || out.ID != 8 {
		t.Fatal(out, err)
	}
	r := fake.Requests()[0]
	if r.Header.Get("Authorization") != "Bearer tk" || r.Header.Get("X-App") != "k" || r.Header.Get("Content-Type") != "application/json" || string(r.Body) != `{"nome":"Ana"}` {
		t.Fatalf("%+v", r)
	}
	var se *StatusError
	if err := c.GetJSON(context.Background(), "/x", nil); !errors.As(err, &se) || se.Status != 422 {
		t.Fatal(err)
	}
	resp, err := c.R().Query("p", "2").Get(context.Background(), "/x")
	if err != nil || resp.OK() || fake.Requests()[2].Query != "p=2" {
		t.Fatal(resp, err)
	}
}

func TestRetrySoIdempotente(t *testing.T) {
	fake := NewFake().On("GET /a", 503, "").On("GET /a", 503, "").On("GET /a", 200, "ok").
		On("POST /a", 503, "").On("POST /a", 200, "ok")
	c := New(Options{BaseURL: "http://api", Retries: 3, Backoff: time.Millisecond, Transport: fake})
	resp, err := c.Get(context.Background(), "/a")
	if err != nil || resp.String() != "ok" || len(fake.Requests()) != 3 {
		t.Fatal(resp, err, len(fake.Requests()))
	}
	resp, _ = c.R().Post(context.Background(), "/a")
	if resp.Status != 503 || len(fake.Requests()) != 4 {
		t.Fatal("POST repetido sem RetryAll")
	}
}

func TestTimeoutELimite(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.URL.Path == "/lento" {
			time.Sleep(200 * time.Millisecond)
		}
		w.Write(make([]byte, 100))
	}))
	defer srv.Close()
	c := New(Options{BaseURL: srv.URL, Timeout: 20 * time.Millisecond, MaxBody: 50, Retries: 1, Backoff: time.Millisecond})
	if _, err := c.Get(context.Background(), "/lento"); err == nil || n.Load() != 2 {
		t.Fatal("sem timeout/retry", err, n.Load())
	}
	if _, err := c.Get(context.Background(), "/grande"); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatal(err)
	}
}

func TestUseDoEnv(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("HTTP_PAGTO_URL=http://gw\nHTTP_PAGTO_TIMEOUT=3s\nHTTP_PAGTO_RETRIES=2\n"), 0o600)
	if err := environment.Load(p); err != nil {
		t.Fatal(err)
	}
	c := Use("pagto")
	if c.opt.BaseURL != "http://gw" || c.opt.Timeout != 3*time.Second || c.opt.Retries != 2 || Use("PAGTO") != c {
		t.Fatalf("%+v", c.opt)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("sem pânico")
		}
	}()
	Use("nao-existe")
}
