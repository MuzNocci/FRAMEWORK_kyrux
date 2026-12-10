package captcha

import (
	"bytes"
	"crypto/hmac"
	"encoding/base64"
	"encoding/binary"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kyrux/core/router"
	"kyrux/core/security/session"
)

// imageRequest chama ImageHandler numa requisição nova e devolve a resposta
// e o cookie do captcha.
func imageRequest(t *testing.T, store *Store) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/captcha/image", nil)
	rec := httptest.NewRecorder()
	store.ImageHandler()(&router.Context{Writer: rec, Request: req})
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName() {
			return rec, c
		}
	}
	t.Fatal("ImageHandler não gravou o cookie do captcha")
	return nil, nil
}

// codeFromCookie descobre o código testando os 100 mil possíveis contra a
// assinatura — só possível aqui porque o teste conhece a chave.
func codeFromCookie(t *testing.T, c *http.Cookie) string {
	t.Helper()
	raw, _ := base64.RawURLEncoding.DecodeString(c.Value)
	exp := int64(binary.BigEndian.Uint64(raw[:8]))
	nonce := raw[8 : 8+nonceLen]
	mac := raw[8+nonceLen+macLen:]
	for n := 0; n < 100000; n++ {
		code := []byte("00000")
		for i, v := 4, n; i >= 0; i, v = i-1, v/10 {
			code[i] = byte('0' + v%10)
		}
		if hmac.Equal(mac, sign("code", exp, nonce, string(code))) {
			return string(code)
		}
	}
	t.Fatal("código não encontrado")
	return ""
}

func verify(store *Store, c *http.Cookie, answer string) bool {
	req := httptest.NewRequest(http.MethodPost, "/form", nil)
	if c != nil {
		req.AddCookie(c)
	}
	return store.Verify(&router.Context{Writer: httptest.NewRecorder(), Request: req}, answer)
}

func TestImageHandlerServePNGComHeadersCorretos(t *testing.T) {
	rec, _ := imageRequest(t, NewStore(nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if _, err := png.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil {
		t.Fatalf("corpo não é PNG: %v", err)
	}
}

func TestVerifyAceitaRespostaCertaUmaVezSo(t *testing.T) {
	store := NewStore(nil)
	_, c := imageRequest(t, store)
	code := codeFromCookie(t, c)
	if !verify(store, c, " "+code+" ") {
		t.Fatal("resposta certa deveria passar")
	}
	if verify(store, c, code) {
		t.Fatal("o mesmo desafio não pode valer duas vezes")
	}
}

func TestVerifyErrarConsomeODesafio(t *testing.T) {
	store := NewStore(nil)
	_, c := imageRequest(t, store)
	code := codeFromCookie(t, c)
	wrong := "00000"
	if code == wrong {
		wrong = "11111"
	}
	if verify(store, c, wrong) {
		t.Fatal("resposta errada não pode passar")
	}
	if verify(store, c, code) {
		t.Fatal("depois de errar, o desafio deveria estar consumido")
	}
}

func TestVerifySemCookieOuCookieAdulterado(t *testing.T) {
	store := NewStore(nil)
	if verify(store, nil, "12345") {
		t.Fatal("sem cookie não pode passar")
	}
	_, c := imageRequest(t, store)
	raw, _ := base64.RawURLEncoding.DecodeString(c.Value)
	raw[9] ^= 0xff // mexe no nonce
	forged := &http.Cookie{Name: c.Name, Value: base64.RawURLEncoding.EncodeToString(raw)}
	if verify(store, forged, codeFromCookie(t, c)) {
		t.Fatal("cookie adulterado não pode passar")
	}
	if len(store.used) != 0 {
		t.Fatal("nonce de cookie não autêntico não deveria entrar na lista de usados")
	}
}

func TestCookieNaoTemOCodigo(t *testing.T) {
	_, c := imageRequest(t, NewStore(nil))
	code := codeFromCookie(t, c)
	raw, _ := base64.RawURLEncoding.DecodeString(c.Value)
	if bytes.Contains(raw, []byte(code)) || bytes.Contains([]byte(c.Value), []byte(code)) {
		t.Fatal("o código não pode aparecer no cookie")
	}
}

// Item de segurança 1: o flood de pedidos de captcha não pode bloquear o
// login. O captcha não cria sessão, e sessões anônimas têm teto próprio.
func TestFloodDeCaptchaNaoBloqueiaLogin(t *testing.T) {
	sessions := session.NewStore(time.Hour)
	sessions.SetLimits(100, 20)
	store := NewStore(sessions)
	for i := 0; i < 500; i++ {
		imageRequest(t, store)
	}
	if total, _ := sessions.Count(); total != 0 {
		t.Fatalf("captcha não deveria criar sessões, criou %d", total)
	}
	// Mesmo com o teto anônimo lotado, sessão de login continua possível.
	for i := 0; i < 100; i++ {
		sessions.New()
	}
	if _, err := sessions.NewForKey("user:1"); err != nil {
		t.Fatalf("login bloqueado por sessões anônimas: %v", err)
	}
}
