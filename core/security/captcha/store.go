package captcha

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"kyrux/core/router"
	"kyrux/core/security/session"
)

// TTL é a validade de um desafio: depois disso, a resposta é recusada e o
// visitante precisa de uma imagem nova.
const TTL = 5 * time.Minute

// maxUsed limita a lista de desafios já respondidos (uso único). Ao lotar,
// os expirados saem; se mesmo assim estiver cheia, um décimo das entradas é
// descartado (o pior efeito é um desafio voltar a valer dentro dos 5 minutos
// de validade, em vez de o captcha recusar todo mundo).
const maxUsed = 100_000

// Store liga New/PNG ao visitante sem guardar nada no servidor: o código vai
// num cookie assinado (HMAC do código com chave secreta, mais validade e um
// nonce), nunca em texto claro. Antes, cada pedido de imagem sem cookie
// criava uma sessão — um flood de pedidos lotava o store de sessões e
// bloqueava o login de todos. Agora o captcha não ocupa sessão nenhuma.
//
// Uso único: um desafio respondido certo é lembrado (pelo nonce) até
// expirar, e não vale de novo. Errar também consome o desafio — uma nova
// imagem é sempre necessária para uma nova tentativa.
type Store struct {
	mu   sync.Mutex
	used map[string]time.Time // nonce → expiração
}

// NewStore cria o Store de captcha. O parâmetro sessions é mantido por
// compatibilidade e não é mais usado: o captcha não cria sessões.
func NewStore(_ *session.Store) *Store {
	return &Store{used: map[string]time.Time{}}
}

var (
	keyMu sync.RWMutex
	key   = mustRandomKey()
)

func mustRandomKey() []byte {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("captcha: " + err.Error())
	}
	return b
}

// SetSecret define a chave que assina os cookies do captcha. O bootstrap
// chama com uma chave derivada de SECRET_KEY, para todas as réplicas
// aceitarem o mesmo cookie. Sem chamada, vale uma chave aleatória do processo.
func SetSecret(secret string) {
	if secret == "" {
		return
	}
	keyMu.Lock()
	key = []byte(secret)
	keyMu.Unlock()
}

// CookieName segue a mesma regra do cookie de sessão: prefixo __Host- em
// produção (Secure obrigatório).
func CookieName() string {
	if session.SecureDefault() {
		return "__Host-kyrux_captcha"
	}
	return "kyrux_captcha"
}

const (
	nonceLen  = 12
	macLen    = 32
	cookieLen = 8 + nonceLen + 2*macLen
)

// sign: label "id" autentica o desafio (validade + nonce, sem o código) e
// "code" amarra o código. Assim Verify só consome nonces emitidos por este
// servidor, e o código nunca aparece no cookie.
func sign(label string, exp int64, nonce []byte, code string) []byte {
	keyMu.RLock()
	m := hmac.New(sha256.New, key)
	keyMu.RUnlock()
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(exp))
	m.Write([]byte("kyrux-captcha|" + label + "|"))
	m.Write(b[:])
	m.Write(nonce)
	m.Write([]byte(code))
	return m.Sum(nil)
}

// ImageHandler devolve um router.HandlerFunc pronto pra registrar como rota
// GET — a cada requisição gera um código novo, grava o cookie assinado
// (substituindo o anterior) e serve a imagem PNG (sem cache: Cache-Control:
// no-store, pra um "gerar outro" no front nunca reusar uma imagem antiga).
func (s *Store) ImageHandler() router.HandlerFunc {
	return func(ctx *router.Context) {
		code, err := New()
		if err != nil {
			log.Printf("captcha: erro ao gerar código: %v", err)
			ctx.Error(500)
			return
		}
		nonce := make([]byte, nonceLen)
		if _, err := rand.Read(nonce); err != nil {
			log.Printf("captcha: erro ao gerar nonce: %v", err)
			ctx.Error(500)
			return
		}
		exp := time.Now().Add(TTL).Unix()
		raw := make([]byte, 0, cookieLen)
		raw = binary.BigEndian.AppendUint64(raw, uint64(exp))
		raw = append(raw, nonce...)
		raw = append(raw, sign("id", exp, nonce, "")...)
		raw = append(raw, sign("code", exp, nonce, code)...)

		png, err := PNG(code)
		if err != nil {
			log.Printf("captcha: erro ao renderizar imagem: %v", err)
			ctx.Error(500)
			return
		}

		http.SetCookie(ctx.Writer, &http.Cookie{
			Name:     CookieName(),
			Value:    base64.RawURLEncoding.EncodeToString(raw),
			Path:     "/",
			MaxAge:   int(TTL / time.Second),
			HttpOnly: true,
			Secure:   session.SecureDefault() || ctx.Request.TLS != nil,
			SameSite: http.SameSiteStrictMode,
		})
		h := ctx.Writer.Header()
		h.Set("Content-Type", "image/png")
		h.Set("Cache-Control", "no-store")
		ctx.Writer.Write(png)
	}
}

// Verify confere answer contra o desafio do cookie e o consome (uso único)
// independente do resultado. Apaga o cookie na resposta.
func (s *Store) Verify(ctx *router.Context, answer string) bool {
	c, err := ctx.Request.Cookie(CookieName())
	if err != nil {
		return false
	}
	http.SetCookie(ctx.Writer, &http.Cookie{
		Name: CookieName(), Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: session.SecureDefault() || ctx.Request.TLS != nil, SameSite: http.SameSiteStrictMode,
	})
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(raw) != cookieLen {
		return false
	}
	exp := int64(binary.BigEndian.Uint64(raw[:8]))
	nonce := raw[8 : 8+nonceLen]
	idMac := raw[8+nonceLen : 8+nonceLen+macLen]
	mac := raw[8+nonceLen+macLen:]
	now := time.Now()
	if now.Unix() > exp || !hmac.Equal(idMac, sign("id", exp, nonce, "")) {
		return false
	}
	// Consome o desafio antes de conferir a resposta: errar também gasta.
	if !s.consume(string(nonce), time.Unix(exp, 0), now) {
		return false
	}
	answer = strings.TrimSpace(answer)
	return len(answer) == CodeLength && hmac.Equal(mac, sign("code", exp, nonce, answer))
}

// consume marca o nonce como usado; false se já foi usado.
func (s *Store) consume(nonce string, exp, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.used[nonce]; seen {
		return false
	}
	if len(s.used) >= maxUsed {
		for n, e := range s.used {
			if now.After(e) {
				delete(s.used, n)
			}
		}
		drop := maxUsed / 10
		for n := range s.used {
			if drop == 0 {
				break
			}
			delete(s.used, n)
			drop--
		}
	}
	s.used[nonce] = exp
	return true
}
