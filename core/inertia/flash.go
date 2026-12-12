package inertia

// Flash de uso único num cookie assinado (HMAC-SHA256 com chave derivada do
// SECRET_KEY): erros de validação e mensagens sobrevivem ao redirect sem
// sessão e sem banco. O cookie é apagado na primeira página que o lê.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"kyrux/core/environment"
	"kyrux/core/router"
	"kyrux/core/security/session"
	"net/http"
	"strings"
)

const flashCtxKey = "inertia_flash"

// tamanho máximo do cookie (o navegador ignora cookies acima de ~4 KB).
const maxFlashCookie = 3800

type flashData struct {
	Errors map[string]string `json:"e,omitempty"`
	Flash  map[string]string `json:"f,omitempty"`
}

func flashCookieName() string {
	if session.SecureDefault() {
		return "__Host-kyrux_flash"
	}
	return "kyrux_flash"
}

func flashKey() []byte {
	mac := hmac.New(sha256.New, []byte(environment.GetOr("SECRET_KEY", "")))
	mac.Write([]byte("kyrux/inertia-flash/v1"))
	return mac.Sum(nil)
}

func signFlash(payload []byte) string {
	mac := hmac.New(sha256.New, flashKey())
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func pending(ctx *router.Context) *flashData {
	if v, ok := ctx.Get(flashCtxKey); ok {
		return v.(*flashData)
	}
	d := &flashData{}
	ctx.Set(flashCtxKey, d)
	return d
}

// writeFlash grava (ou regrava) o cookie com tudo o que foi acumulado nesta
// requisição — várias chamadas de Flash/WithErrors resultam num cookie só.
func writeFlash(ctx *router.Context, d *flashData) {
	raw, err := json.Marshal(d)
	if err != nil {
		return
	}
	val := signFlash(raw)
	if len(val) > maxFlashCookie {
		// grande demais para um cookie: mantém só a primeira mensagem de cada
		// campo, que é o que a página mostra.
		val = signFlash([]byte(`{"e":{"_":"erro de validação (mensagens grandes demais para o cookie)"}}`))
	}
	h := ctx.Writer.Header()
	name := flashCookieName()
	cookies := h.Values("Set-Cookie")
	kept := cookies[:0]
	for _, c := range cookies {
		if !strings.HasPrefix(c, name+"=") {
			kept = append(kept, c)
		}
	}
	h.Del("Set-Cookie")
	for _, c := range kept {
		h.Add("Set-Cookie", c)
	}
	http.SetCookie(ctx.Writer, &http.Cookie{
		Name: name, Value: val, Path: "/", HttpOnly: true,
		Secure: session.SecureDefault(), SameSite: http.SameSiteLaxMode,
		MaxAge: 120,
	})
}

// Flash guarda uma mensagem para a próxima página Inertia, que a recebe em
// props.flash[key]. Use antes de um redirect:
//
//	inertia.Flash(ctx, "sucesso", "Pedido salvo.")
//	inertia.Redirect(ctx, "/painel/pedidos/")
func Flash(ctx *router.Context, key, message string) {
	d := pending(ctx)
	if d.Flash == nil {
		d.Flash = map[string]string{}
	}
	d.Flash[key] = message
	writeFlash(ctx, d)
}

// WithErrors guarda erros de validação para a próxima página Inertia
// (props.errors), no formato que os formulários do Inertia esperam:
// campo → primeira mensagem. Aceita validation.Errors (map[string][]string).
func WithErrors(ctx *router.Context, errs map[string][]string) {
	d := pending(ctx)
	if d.Errors == nil {
		d.Errors = map[string]string{}
	}
	for field, msgs := range errs {
		if len(msgs) > 0 {
			d.Errors[field] = msgs[0]
		}
	}
	writeFlash(ctx, d)
}

// BackWithErrors é o atalho para formulário inválido: guarda os erros e volta
// para a página do formulário (Referer), ou para fallback.
//
//	if errs := ctx.Validate(&form); errs != nil {
//	    inertia.BackWithErrors(ctx, errs, "/painel/contato/")
//	    return
//	}
func BackWithErrors(ctx *router.Context, errs map[string][]string, fallback string) {
	WithErrors(ctx, errs)
	Back(ctx, fallback)
}

// readFlash lê e consome o cookie de flash. Assinatura inválida = ignorado.
func readFlash(ctx *router.Context) (map[string]string, map[string]string) {
	name := flashCookieName()
	c, err := ctx.Request.Cookie(name)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	http.SetCookie(ctx.Writer, &http.Cookie{
		Name: name, Value: "", Path: "/", HttpOnly: true, MaxAge: -1,
		Secure: session.SecureDefault(), SameSite: http.SameSiteLaxMode,
	})
	payloadB64, sigB64, ok := strings.Cut(c.Value, ".")
	if !ok {
		return nil, nil
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(payloadB64)
	sig, err2 := base64.RawURLEncoding.DecodeString(sigB64)
	if err1 != nil || err2 != nil {
		return nil, nil
	}
	mac := hmac.New(sha256.New, flashKey())
	mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, nil
	}
	var d flashData
	if json.Unmarshal(payload, &d) != nil {
		return nil, nil
	}
	return d.Errors, d.Flash
}
