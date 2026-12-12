package csrf

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html/template"
	"kyrux/core/environment"
	kyerrors "kyrux/core/errors"
	"kyrux/core/render"
	"kyrux/core/router"
	"net/http"
	"strings"
	"sync/atomic"
)

const (
	baseCookieName = "kyrux_csrf"
	fieldName      = "kyrux_csrf_token"
	headerName     = "X-CSRF-Token"
	xsrfHeaderName = "X-XSRF-TOKEN" // enviado pelo cliente do Inertia (lê o cookie XSRFCookieName)
	tokenLen       = 32
	rawKey         = "csrf_raw"   // token bruto (cookie) — colocado pelo middleware
	contextKey     = "csrf_token" // token assinado — computado lazy e cacheado por request

	// maxRequestBody limita o corpo de qualquer POST/PUT/PATCH/DELETE lido
	// por este middleware (inclui uploads multipart, ex: anexos do
	// formulário de briefing). Sem isso, request.FormValue no multipart
	// chama ParseMultipartForm por baixo dos panos, que lê o corpo inteiro
	// — e um corpo grande/malformado demais faz ParseMultipartForm falhar
	// e descartar TODO o form já lido, inclusive o campo do token CSRF que
	// chegou certinho antes do anexo. O sintoma vira "CSRF inválido ou
	// ausente" (403), escondendo que o problema real era o corpo da
	// requisição — ver formValue abaixo, que agora distingue os dois casos.
	maxRequestBody = 20 << 20 // 20MB
)

// cookieName usa o prefixo __Host- quando o cookie sempre viaja com Secure
// (produção) — o prefixo exige Secure sempre ligado, Path=/ e nenhum
// atributo Domain, e os dois últimos já são garantidos no SetCookie abaixo.
// Em dev (secureCookie=false) o prefixo é omitido: navegadores recusam
// silenciosamente um cookie __Host- sem Secure, o que derrubaria CSRF (e
// todo POST/PUT/PATCH/DELETE) em HTTP puro local.
func cookieName() string {
	if secureCookie {
		return "__Host-" + baseCookieName
	}
	return baseCookieName
}

var unsafeMethods = map[string]bool{
	"POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

var secureCookie bool
var atomicSecret atomic.Value
var exemptPrefixes []string

// crossOrigin é a segunda camada: recusa requisições inseguras que o próprio
// navegador marca como vindas de outro site (Sec-Fetch-Site: cross-site) ou
// cujo Origin não bate com o Host — mesmo que o token CSRF tenha vazado.
// Clientes sem esses headers (curl, apps, servidores) passam para a checagem
// do token normalmente.
var crossOrigin = http.NewCrossOriginProtection()

// AddTrustedOrigin libera um Origin externo confiável (ex:
// "https://painel.meusite.com.br") para POST/PUT/PATCH/DELETE cross-origin.
// O token CSRF continua sendo exigido.
func AddTrustedOrigin(origin string) error { return crossOrigin.AddTrustedOrigin(origin) }

// Exempt isenta um prefixo de path da validação CSRF (ex: "/api/").
// Use para APIs autenticadas por Bearer token (RequireAuth), que não usam
// cookies — sem a isenção, clientes JSON puros recebem 403 em POST/PUT/DELETE.
// Chame no bootstrap ou no Register do app, antes de servir requisições.
func Exempt(prefix string) { exemptPrefixes = append(exemptPrefixes, prefix) }

func isExempt(path string) bool {
	for _, p := range exemptPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// SetSecure ativa a flag Secure no cookie CSRF. Deve ser chamado no bootstrap.
func SetSecure(v bool) { secureCookie = v }

// SetSecret configura a chave HMAC usada para assinar os tokens CSRF.
// Deve ser chamado no bootstrap antes de servir requisições.
func SetSecret(key string) { atomicSecret.Store(key) }

// secretKey devolve a chave HMAC do CSRF DERIVADA do SECRET_KEY (separação de
// chaves): o mesmo SECRET_KEY também assina tokens de autenticação; com uma
// chave por finalidade, um valor assinado num contexto nunca vale no outro.
func secretKey() []byte {
	base, _ := atomicSecret.Load().(string)
	if base == "" {
		base = environment.GetOr("SECRET_KEY", "")
	}
	if base == "" {
		panic("csrf: SECRET_KEY não configurado — defina no .env ou chame csrf.SetSecret() no bootstrap")
	}
	mac := hmac.New(sha256.New, []byte(base))
	mac.Write([]byte("kyrux/csrf/v1"))
	return mac.Sum(nil)
}

// XSRFCookieName é o cookie legível por JavaScript com o token assinado,
// escrito pelo adaptador Inertia (core/inertia): o cliente HTTP do Inertia o
// lê e devolve no cabeçalho X-XSRF-TOKEN, aceito por este middleware como o
// X-CSRF-Token. Contém o mesmo valor de {{ csrf_token }} — o cookie bruto
// continua HttpOnly.
const XSRFCookieName = "XSRF-TOKEN"

// FieldName devolve o nome do campo hidden usado para submeter o token CSRF
// em formulários — use para montar forms fora do engine de templates padrão
// (ex: `<input type="hidden" name="` + csrf.FieldName() + `" value="...">`).
func FieldName() string { return fieldName }

// CookieName é o nome do cookie do token bruto (com __Host- em produção).
func CookieName() string { return cookieName() }

// SignToken devolve o token a enviar (campo ou X-CSRF-Token) para o valor
// bruto do cookie. Usado pelo cliente de testes (core/kyruxtest).
func SignToken(raw string) string { return sign(raw) }

// TokenFor devolve o token CSRF assinado da requisição atual — o mesmo valor
// que {{ csrf_token }} injeta no form. Útil para expor o token em respostas
// JSON. A assinatura é computada lazy e cacheada no ctx (uma vez por request).
func TokenFor(ctx *router.Context) string {
	if v, ok := ctx.Get(contextKey); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	v, _ := ctx.Get(rawKey)
	raw, _ := v.(string)
	if raw == "" {
		return ""
	}
	signed := sign(raw)
	ctx.Set(contextKey, signed)
	return signed
}

// RegisterFuncs registra {{ csrf_token }} no FuncMap global de templates.
// Deve ser chamado no bootstrap antes do primeiro render.
func RegisterFuncs() {
	render.AddFunc("csrf_token", func() template.HTML {
		ctx := render.GetCurrentCtx()
		if ctx == nil {
			return ""
		}
		signed := TokenFor(ctx)
		if signed == "" {
			return ""
		}
		return template.HTML(`<input type="hidden" name="` + fieldName + `" value="` + signed + `">`)
	})
}

func Middleware(next router.HandlerFunc) router.HandlerFunc {
	return func(ctx *router.Context) {
		raw, err := getOrCreate(ctx)
		if err != nil {
			http.Error(ctx.Writer, "500 Internal Server Error", http.StatusInternalServerError)
			return
		}
		// Assinatura lazy: o HMAC (~650ns + 10 allocs) só roda na validação
		// de métodos inseguros ou quando {{ csrf_token }}/TokenFor é usado.
		// GETs de JSON/estáticos não pagam a criptografia.
		ctx.Set(rawKey, raw)

		if unsafeMethods[ctx.Request.Method] && !isExempt(ctx.Request.URL.Path) {
			if err := crossOrigin.Check(ctx.Request); err != nil {
				falha(ctx, http.StatusForbidden, "403 Forbidden — requisição de outra origem recusada")
				return
			}
			ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxRequestBody)

			submitted, parseErr := formValue(ctx.Request, fieldName)
			if parseErr != nil {
				falha(ctx, http.StatusBadRequest, "400 Bad Request — não foi possível processar o corpo da requisição (arquivo grande demais ou formulário incompleto)")
				return
			}
			if submitted == "" {
				submitted = ctx.Request.Header.Get(headerName)
			}
			if submitted == "" {
				submitted = ctx.Request.Header.Get(xsrfHeaderName)
			}
			if !valid(raw, submitted) {
				falha(ctx, http.StatusForbidden, "403 Forbidden — CSRF token inválido ou ausente")
				return
			}
		}

		next(ctx)
	}
}

// falha responde a recusa do CSRF. Se o projeto registrou uma página para o
// código (kyerrors.Set), ela é usada — o visitante vê a página do site, não
// texto puro; senão, mantém a mensagem em texto, que diz o motivo exato.
func falha(ctx *router.Context, code int, msg string) {
	if h, ok := kyerrors.Handler(code); ok {
		h(ctx.Writer, ctx.Request)
		return
	}
	http.Error(ctx.Writer, msg, code)
}

// formValue lê o valor de key no corpo da requisição (form comum ou
// multipart), devolvendo o erro de parse separado de "campo ausente" — ao
// contrário de (*http.Request).FormValue, que engole qualquer erro e
// devolve "" tanto pra "não veio" quanto pra "corpo grande/malformado
// demais pra ler" (ver o comentário de maxRequestBody acima).
func formValue(r *http.Request, key string) (string, error) {
	if r.Form == nil {
		if ct := r.Header.Get("Content-Type"); strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				return "", err
			}
		} else if err := r.ParseForm(); err != nil {
			return "", err
		}
	}
	if vs := r.Form[key]; len(vs) > 0 {
		return vs[0], nil
	}
	return "", nil
}

// getOrCreate devolve o token bruto armazenado no cookie, criando-o se necessário.
func getOrCreate(ctx *router.Context) (raw string, err error) {
	if c, cerr := ctx.Request.Cookie(cookieName()); cerr == nil && c.Value != "" {
		raw = c.Value
	} else {
		raw, err = generate()
		if err != nil {
			return
		}
		http.SetCookie(ctx.Writer, &http.Cookie{
			Name:  cookieName(),
			Value: raw,
			// HttpOnly true: nada no framework lê o cookie via JS — o token
			// submetido em formulários/AJAX é sempre o HMAC assinado, lido do
			// hidden input renderizado no servidor ({{ csrf_token }}), nunca
			// do cookie bruto (ver apps/docs/.../08-csrf.md). O cookie só
			// precisa viajar de volta ao servidor no header Cookie padrão.
			HttpOnly: true,
			Secure:   secureCookie,
			SameSite: http.SameSiteStrictMode,
			Path:     "/",
		})
	}
	return
}

func generate() (string, error) {
	b := make([]byte, tokenLen)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("csrf: falha ao gerar token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// sign retorna HMAC-SHA256(secretKey, token) — resistente a bypass via XSS.
func sign(token string) string {
	mac := hmac.New(sha256.New, secretKey())
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// valid verifica se o valor submetido é o HMAC correto do token do cookie.
func valid(rawCookie, submitted string) bool {
	if len(submitted) == 0 {
		return false
	}
	expected := sign(rawCookie)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(submitted)) == 1
}
