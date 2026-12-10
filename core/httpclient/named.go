package httpclient

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"kyrux/core/environment"
)

var (
	namedMu sync.Mutex
	named   = map[string]*Client{}
)

// Register guarda um cliente com nome (sobrepõe o do .env).
func Register(name string, c *Client) {
	namedMu.Lock()
	named[strings.ToLower(name)] = c
	namedMu.Unlock()
}

// Use devolve o cliente name, criado na primeira chamada a partir do .env:
//
//	HTTP_PAGAMENTOS_URL=https://api.gateway.com
//	HTTP_PAGAMENTOS_TIMEOUT=10s
//	HTTP_PAGAMENTOS_TOKEN=...
//	HTTP_PAGAMENTOS_RETRIES=2
//
// Sem HTTP_<NOME>_URL, entra em pânico — é erro de configuração.
func Use(name string) *Client {
	key := strings.ToLower(name)
	namedMu.Lock()
	defer namedMu.Unlock()
	if c, ok := named[key]; ok {
		return c
	}
	p := "HTTP_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_"
	base := environment.Get(p + "URL")
	if base == "" {
		panic("httpclient: cliente " + name + " sem " + p + "URL no .env")
	}
	opt := Options{BaseURL: base, Token: environment.Get(p + "TOKEN")}
	if d, err := time.ParseDuration(environment.Get(p + "TIMEOUT")); err == nil {
		opt.Timeout = d
	}
	if n, err := strconv.Atoi(environment.Get(p + "RETRIES")); err == nil {
		opt.Retries = n
	}
	c := New(opt)
	named[key] = c
	return c
}
