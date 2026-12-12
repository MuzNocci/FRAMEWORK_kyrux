package middleware

import (
	"kyrux/core/database"
	kyerrors "kyrux/core/errors"
	"kyrux/core/router"
	"kyrux/core/security/auth"
	"kyrux/core/security/session"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func AllowedHosts(hosts []string, debug bool) router.MiddlewareFunc {
	allowed := make(map[string]struct{}, len(hosts))
	wildcard := false
	for _, h := range hosts {
		if h == "*" {
			wildcard = true
			break
		}
		allowed[strings.ToLower(h)] = struct{}{}
	}
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			if debug || wildcard {
				next(ctx)
				return
			}
			// net.SplitHostPort trata IPv6 ([::1]:8000) corretamente;
			// sem porta, remove só os colchetes do literal IPv6.
			host := ctx.Request.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			host = strings.ToLower(strings.Trim(host, "[]"))
			if _, ok := allowed[host]; !ok {
				kyerrors.Render(ctx.Writer, ctx.Request, http.StatusBadRequest)
				return
			}
			next(ctx)
		}
	}
}

func RequireAuth(a *auth.Authenticator) router.MiddlewareFunc {
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			header := ctx.Request.Header.Get("Authorization")
			token, ok := strings.CutPrefix(header, "Bearer ")
			if !ok || token == "" {
				ctx.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			claims, err := a.ValidateToken(token)
			if err != nil {
				ctx.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			ctx.Set("claims", claims)
			next(ctx)
		}
	}
}

var (
	corsAllowMethodsHeader = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	corsAllowHeadersHeader = "Content-Type, Authorization, X-CSRF-Token"
	corsMaxAgeHeader       = "86400"
)

func CORS(allowedOrigins []string) router.MiddlewareFunc {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[o] = struct{}{}
	}
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			origin := ctx.Request.Header.Get("Origin")
			if _, ok := allowed[origin]; ok {
				h := ctx.Writer.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Vary", "Origin")
			}
			if ctx.Request.Method == http.MethodOptions {
				h := ctx.Writer.Header()
				h.Set("Access-Control-Allow-Methods", corsAllowMethodsHeader)
				h.Set("Access-Control-Allow-Headers", corsAllowHeadersHeader)
				h.Set("Access-Control-Max-Age", corsMaxAgeHeader)
				ctx.Writer.WriteHeader(http.StatusNoContent)
				return
			}
			next(ctx)
		}
	}
}

// SecureHeaders adiciona cabeçalhos de segurança em produção.
// Deve ser registrado com r.Use() no bootstrap quando !debug.
// Slice em vez de map: sem hash walk no hot path (roda em toda request).
//
// A Content-Security-Policy fica de fora deste slice — é a única exceção
// configurável (ver SetCSP/CSP logo abaixo), os outros cabeçalhos são fixos
// de propósito.
var staticSecureHeaders = [...][2]string{
	{"Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload"},
	{"X-Content-Type-Options", "nosniff"},
	{"X-Frame-Options", "DENY"},
	{"Referrer-Policy", "strict-origin-when-cross-origin"},
	{"Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), bluetooth=(), hid=(), midi=(), display-capture=(), browsing-topics=(), interest-cohort=()"},
	{"X-Permitted-Cross-Domain-Policies", "none"},
	// Isola a janela de popups/abas de outra origem (window.opener) — barra
	// ataques do tipo tabnabbing e vazamentos entre origens (Spectre/XS-Leaks).
	{"Cross-Origin-Opener-Policy", "same-origin"},
	{"Origin-Agent-Cluster", "?1"},
	{"X-DNS-Prefetch-Control", "off"},
}

// DefaultCSP é a Content-Security-Policy usada por SecureHeaders enquanto
// SetCSP não for chamado — estrita o suficiente pra a maioria dos sites
// sem terceiro nenhum (sem scripts/estilos/fontes externas). Além das
// origens de conteúdo, trava os vetores que default-src NÃO cobre:
// object-src (plugins), base-uri (<base> injetado redireciona URLs
// relativas), form-action (formulário injetado enviando dados para fora) e
// frame-ancestors (clickjacking — equivalente moderno do X-Frame-Options).
const DefaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

var cspPolicy atomic.Value // string — sempre lido via CSP(), nunca direto

func init() {
	cspPolicy.Store(DefaultCSP)
}

// SetCSP troca a Content-Security-Policy padrão enviada por SecureHeaders
// em toda rota — chame no bootstrap, normalmente a partir de uma variável
// de ambiente (ex: CSP_POLICY), antes de servir qualquer requisição.
// policy vazia é ignorada (mantém o valor atual — nunca zera a proteção
// por engano com uma string vazia vinda de config ausente).
func SetCSP(policy string) {
	if policy != "" {
		cspPolicy.Store(policy)
	}
}

// CSP devolve a Content-Security-Policy ativa no momento (DefaultCSP, ou o
// que SetCSP configurou por último).
func CSP() string {
	v, _ := cspPolicy.Load().(string)
	return v
}

func SecureHeaders(next router.HandlerFunc) router.HandlerFunc {
	return func(ctx *router.Context) {
		h := ctx.Writer.Header()
		for _, kv := range staticSecureHeaders {
			h.Set(kv[0], kv[1])
		}
		h.Set("Content-Security-Policy", CSP())
		next(ctx)
	}
}

// CSPOverride devolve um middleware por rota que sobrescreve só a
// Content-Security-Policy da resposta — pra páginas com uma necessidade
// pontual (um script/iframe de terceiro só ali, ex: um mapa incorporado ou
// um provedor de captcha) sem afrouxar a política padrão do resto do site.
// Funciona porque middleware por rota roda depois do global (SecureHeaders
// inclusive) na cadeia — ver router.Router.chain — então o Set aqui
// substitui, nunca soma, o header que SecureHeaders já escreveu. Também
// funciona sem SecureHeaders ativo (development): só adiciona um header a
// mais, inofensivo.
//
//	router.Path("GET", "/contato/",
//	    secmiddleware.CSPOverride(minhaPolicy)(views.ContactView(fw)), "contact"),
func CSPOverride(policy string) router.MiddlewareFunc {
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			ctx.Writer.Header().Set("Content-Security-Policy", policy)
			next(ctx)
		}
	}
}

// LocalhostOnly rejeita requisições que não venham de 127.0.0.1 ou ::1.
// Use para proteger endpoints internos registrados com r.Internal().
func LocalhostOnly(next router.HandlerFunc) router.HandlerFunc {
	return func(ctx *router.Context) {
		if !isLocalhost(ctx.Request.RemoteAddr) {
			http.Error(ctx.Writer, "403 Forbidden", http.StatusForbidden)
			return
		}
		next(ctx)
	}
}

// LocalhostOnlyHandler é a variante http.Handler de LocalhostOnly.
// Use para proteger handlers registrados com r.HandlePrefix().
func LocalhostOnlyHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalhost(r.RemoteAddr) {
			http.Error(w, "403 Forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLocalhost(remoteAddr string) bool {
	ip := clientIP(remoteAddr)
	return ip == "127.0.0.1" || ip == "::1"
}

// rlEntry é a janela de contagem de um IP no RateLimit.
type rlEntry struct {
	count int
	reset time.Time
}

// RateLimit limita requisições por IP: no máximo max requisições por janela.
// Excedentes recebem 429 com Retry-After. Use nas rotas de autenticação para
// conter brute force — o custo do Argon2id torna o login um alvo de DoS:
//
//	router.Path("POST", "/login/", secmiddleware.RateLimit(10, time.Minute)(views.LoginPost(fw)), "login_post"),
//
// O estado é por processo (memória). Atrás de proxy reverso, configure o
// proxy para preservar o IP real ou aplique o limite no próprio proxy.
//
// IPv6 é agrupado por /64 (o bloco que um único cliente costuma receber),
// senão bastaria trocar de endereço dentro do próprio bloco para escapar do
// limite. O mapa tem teto (MaxRateLimitEntries): lotado, os clientes novos
// dividem um balde comum, também limitado — a memória não cresce sem fim
// num ataque com muitos IPs.
func RateLimit(max int, window time.Duration) router.MiddlewareFunc {
	var (
		mu        sync.Mutex
		entries   = make(map[string]*rlEntry)
		lastSweep = time.Now()
	)
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			ip := rateKey(realIP(ctx.Request))
			now := time.Now()

			mu.Lock()
			// Sweep periódico: remove janelas expiradas para o mapa não crescer sem teto.
			if now.Sub(lastSweep) > window {
				for k, e := range entries {
					if now.After(e.reset) {
						delete(entries, k)
					}
				}
				lastSweep = now
			}
			e, ok := entries[ip]
			if !ok && len(entries) >= MaxRateLimitEntries {
				for k, old := range entries {
					if now.After(old.reset) {
						delete(entries, k)
					}
				}
				lastSweep = now
				if len(entries) >= MaxRateLimitEntries {
					ip = overflowKey
					e, ok = entries[ip]
				}
			}
			if !ok || now.After(e.reset) {
				e = &rlEntry{reset: now.Add(window)}
				entries[ip] = e
			}
			e.count++
			blocked := e.count > max
			retryAfter := int(time.Until(e.reset).Seconds()) + 1
			mu.Unlock()

			if blocked {
				ctx.Writer.Header().Set("Retry-After", strconv.Itoa(retryAfter))
				kyerrors.Render(ctx.Writer, ctx.Request, http.StatusTooManyRequests)
				return
			}
			next(ctx)
		}
	}
}

// MaxRateLimitEntries é o teto de clientes distintos acompanhados por cada
// RateLimit dentro da janela.
var MaxRateLimitEntries = 100_000

// overflowKey é o balde comum dos clientes novos quando o mapa lota.
const overflowKey = "overflow"

// rateKey agrupa IPv6 por /64; IPv4 fica como está.
func rateKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Is4() || addr.Is4In6() {
		if err == nil && addr.Is4In6() {
			return addr.Unmap().String()
		}
		return ip
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// trustedProxyHeader, quando definido, é o header do qual o IP real do cliente
// é lido (ex: "X-Forwarded-For"). Só ative se o Kyrux estiver atrás de um proxy
// reverso confiável. Configurado no bootstrap via TRUSTED_PROXY_HEADER.
var trustedProxyHeader string

// SetTrustedProxyHeader define o header de IP real do cliente (proxy confiável).
// String vazia (padrão) usa apenas RemoteAddr — seguro em qualquer topologia.
func SetTrustedProxyHeader(h string) { trustedProxyHeader = h }

// realIP resolve o IP do cliente. Atrás de proxy confiável, lê o ÚLTIMO IP do
// header configurado: é o que o proxy confiável acrescentou (o endereço de quem
// se conectou a ele). Os anteriores vêm do próprio cliente e podem ser forjados
// — usar o primeiro deixaria um atacante escapar do RateLimit mandando
// "X-Forwarded-For: <ip qualquer>" (nginx com $proxy_add_x_forwarded_for, por
// exemplo, preserva o valor recebido e só acrescenta no fim). Com um proxy que
// SOBRESCREVE o header (Caddy com header_up), há um único IP e o resultado é igual.
func realIP(r *http.Request) string {
	if trustedProxyHeader != "" {
		if v := r.Header.Get(trustedProxyHeader); v != "" {
			if i := strings.LastIndexByte(v, ','); i != -1 {
				v = v[i+1:]
			}
			if ip := strings.TrimSpace(v); ip != "" {
				return ip
			}
		}
	}
	return clientIP(r.RemoteAddr)
}

// RealIP expõe a mesma resolução de IP usada pelo RateLimit, para apps que
// registram o IP do cliente (auditoria, alertas de login) com a mesma regra.
func RealIP(r *http.Request) string { return realIP(r) }

// clientIP extrai o IP (sem porta) de um RemoteAddr, com suporte a IPv6.
func clientIP(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return strings.Trim(remoteAddr, "[]")
}

// MaxBodySize limita o tamanho do corpo da requisição.
// Use com r.Use() para aplicar globalmente ou por rota.
func MaxBodySize(maxBytes int64) router.MiddlewareFunc {
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			// Sem corpo (GET/HEAD típicos) não há o que limitar — evita
			// alocar o wrapper na maioria das requests SSR.
			if ctx.Request.Body != nil && ctx.Request.Body != http.NoBody {
				ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxBytes)
			}
			next(ctx)
		}
	}
}

// RequireLogin protege rotas SSR que exigem sessão ativa.
// É um no-op completo quando DB_ENABLED=false — nenhuma leitura de sessão ocorre.
// Se não houver sessão válida, redireciona para loginURL com ?next=<caminho_atual>.
// Caso contrário, coloca a sessão em ctx com a chave "session".
func RequireLogin(store *session.Store, loginURL string) router.MiddlewareFunc {
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			if !auth.IsDBEnabled() {
				next(ctx)
				return
			}
			sess, ok := session.FromRequest(ctx.Request, store)
			if !ok {
				dest, _ := url.Parse(loginURL)
				q := dest.Query()
				q.Set("next", ctx.Request.URL.RequestURI())
				dest.RawQuery = q.Encode()
				http.Redirect(ctx.Writer, ctx.Request, dest.String(), http.StatusFound)
				return
			}
			ctx.Set("session", sess)
			next(ctx)
		}
	}
}

// RequireVerifiedEmail exige login e e-mail verificado (auth.VerifyEmail).
// Sem sessão, manda para o login como RequireLogin; com e-mail não
// verificado, redireciona para noticeURL (a página "confirme o seu e-mail",
// com o botão de reenviar). O resultado positivo fica guardado na sessão
// ("email_verified"): as próximas requisições não consultam o banco. Ao
// trocar o e-mail do usuário, apague essa chave (sess.Delete("email_verified"))
// para voltar a exigir a verificação. No-op com DB_ENABLED=false.
func RequireVerifiedEmail(db *database.DB, store *session.Store, loginURL, noticeURL string) router.MiddlewareFunc {
	login := RequireLogin(store, loginURL)
	return func(next router.HandlerFunc) router.HandlerFunc {
		return login(func(ctx *router.Context) {
			if !auth.IsDBEnabled() {
				next(ctx)
				return
			}
			v, _ := ctx.Get("session")
			sess, _ := v.(*session.Session)
			if sess == nil {
				next(ctx)
				return
			}
			if ok, _ := sess.Get("email_verified"); ok == true {
				next(ctx)
				return
			}
			user, err := auth.GetUser(db, store, ctx.Request)
			if err != nil || !auth.IsEmailVerified(db, user) {
				http.Redirect(ctx.Writer, ctx.Request, noticeURL, http.StatusFound)
				return
			}
			sess.Set("email_verified", true)
			next(ctx)
		})
	}
}

func Recovery() router.MiddlewareFunc {
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			defer func() {
				if rec := recover(); rec != nil {
					kyerrors.RenderPanic(ctx.Writer, ctx.Request, rec, debug.Stack())
				}
			}()
			next(ctx)
		}
	}
}
