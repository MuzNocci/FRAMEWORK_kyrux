// Package inertia é o lado do servidor do protocolo Inertia.js (v3): páginas
// em React, Vue ou Svelte com rotas, validação, autenticação e permissões no
// Go — sem escrever API e sem roteador no frontend.
//
// É opcional e por app: só as rotas que chamam Render pagam alguma coisa, e
// apps comuns (html/template) continuam iguais. Para criar um app pronto:
//
//	go run main.go startapp painel --react   (ou --vue)
//
// Uso:
//
//	var in = inertia.New(inertia.Config{App: "painel"})
//
//	func Register(r *router.Router, fw *bootstrap.Framework) {
//	    in.Share(func(ctx *router.Context) inertia.Props {
//	        return inertia.Props{"app": fw.Settings.App.Name}
//	    })
//	    router.Include(r, []router.URLPattern{
//	        router.Group("/painel", []router.URLPattern{
//	            router.Path("GET", "/", func(ctx *router.Context) {
//	                in.Render(ctx, "Dashboard", inertia.Props{
//	                    "pedidos": func() any { return buscarPedidos() }, // só roda se a prop for enviada
//	                })
//	            }, "painel_home"),
//	        }, in.Middleware),
//	    })
//	}
//
// Diferenças em relação ao adaptador do Laravel Go, todas sem custo nas rotas
// que não usam Inertia:
//
//   - erros de validação e mensagens flash viajam num cookie assinado de uso
//     único, não na sessão — nenhuma leitura/escrita de sessão ou de banco;
//   - props marcadas com Parallel são resolvidas ao mesmo tempo (task.All):
//     uma página com três consultas independentes espera só a mais lenta;
//   - a versão dos assets vem do hash do manifest do Vite, calculado uma vez
//     por build — nada a configurar;
//   - a página inicial vai num <script type="application/json">, compatível
//     com a CSP estrita padrão do Kyrux sem nonce.
package inertia

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"kyrux/core/render"
	"kyrux/core/router"
	"kyrux/core/security/csrf"
	"kyrux/core/security/session"
	"kyrux/core/task"
	"log"
	"net/http"
	"net/url"
	"strings"
)

// Props são os dados entregues ao componente da página.
type Props map[string]any

// Config configura um adaptador. App é obrigatório.
type Config struct {
	// App é o app cujos templates (RootView) e build do Vite são usados.
	App string
	// RootView é o template HTML raiz em apps/<App>/templates. Padrão
	// "app.html". Ele recebe {{ .inertia }} (o elemento onde o frontend
	// monta) e {{ .page }} (o objeto da página, para meta tags).
	RootView string
	// ID do elemento raiz. Padrão "app" (o mesmo do createInertiaApp).
	ID string
	// Version fixa a versão dos assets. Vazio: hash do manifest do Vite do
	// app (muda a cada build; troca de versão recarrega a página inteira).
	Version string
}

// Inertia é um adaptador configurado para um app.
type Inertia struct {
	cfg    Config
	shared []func(*router.Context) Props
}

// New cria um adaptador.
func New(cfg Config) *Inertia {
	if cfg.App == "" {
		panic("inertia: Config.App é obrigatório")
	}
	if cfg.RootView == "" {
		cfg.RootView = "app.html"
	}
	if cfg.ID == "" {
		cfg.ID = "app"
	}
	return &Inertia{cfg: cfg}
}

// Share registra props entregues a todas as páginas deste adaptador (usuário
// logado, nome do app, permissões…). As props da rota têm prioridade.
func (i *Inertia) Share(fn func(ctx *router.Context) Props) *Inertia {
	i.shared = append(i.shared, fn)
	return i
}

// Version devolve a versão atual dos assets.
func (i *Inertia) Version() string {
	if i.cfg.Version != "" {
		return i.cfg.Version
	}
	return render.ViteVersion(i.cfg.App)
}

// ── tipos especiais de prop ──────────────────────────────────────────────────

type optionalProp struct{ fn func() any }
type alwaysProp struct{ v any }
type parallelProp struct {
	fn func(context.Context) (any, error)
}

// Optional marca uma prop que só é calculada quando o frontend pede por ela
// numa recarga parcial (router.reload({ only: ["nome"] })). Nunca vai na
// primeira visita.
func Optional(fn func() any) any { return optionalProp{fn} }

// Always marca uma prop que vai mesmo em recargas parciais que não a pediram.
func Always(v any) any { return alwaysProp{v} }

// Parallel marca uma prop calculada em paralelo com as outras props Parallel
// da mesma resposta — use para consultas independentes. fn recebe o context
// da requisição (cancelado se outra prop falhar). Só é chamada se a prop for
// enviada, como as funções comuns.
func Parallel(fn func(ctx context.Context) (any, error)) any { return parallelProp{fn} }

// ── cabeçalhos do protocolo ──────────────────────────────────────────────────

const (
	hInertia          = "X-Inertia"
	hVersion          = "X-Inertia-Version"
	hLocation         = "X-Inertia-Location"
	hPartialComponent = "X-Inertia-Partial-Component"
	hPartialData      = "X-Inertia-Partial-Data"
	hPartialExcept    = "X-Inertia-Partial-Except"
)

// IsInertia diz se a requisição veio do cliente Inertia (navegação SPA).
func IsInertia(ctx *router.Context) bool {
	return ctx.Request.Header.Get(hInertia) == "true"
}

// ── middleware ────────────────────────────────────────────────────────────────

// Middleware cuida do que o protocolo exige fora do Render. Use no grupo de
// rotas do app (só essas rotas pagam por ele):
//
//   - versão dos assets diferente num GET → 409 com X-Inertia-Location: o
//     cliente recarrega a página inteira e pega o JavaScript novo;
//   - redirect 302 depois de PUT/PATCH/DELETE vira 303, para o navegador
//     seguir com GET (sem isso, alguns repetem o PUT no destino);
//   - Vary: X-Inertia, para caches não confundirem HTML com JSON.
func (i *Inertia) Middleware(next router.HandlerFunc) router.HandlerFunc {
	return func(ctx *router.Context) {
		ctx.Writer.Header().Add("Vary", hInertia)
		if !IsInertia(ctx) {
			next(ctx)
			return
		}
		if i.versionMismatch(ctx) {
			Location(ctx, ctx.Request.URL.RequestURI())
			return
		}
		switch ctx.Request.Method {
		case http.MethodPut, http.MethodPatch, http.MethodDelete:
			orig := ctx.Writer
			ctx.Writer = &seeOther{ResponseWriter: orig}
			defer func() { ctx.Writer = orig }()
		}
		next(ctx)
	}
}

func (i *Inertia) versionMismatch(ctx *router.Context) bool {
	if ctx.Request.Method != http.MethodGet {
		return false
	}
	want := i.Version()
	return want != "" && ctx.Request.Header.Get(hVersion) != want
}

type seeOther struct{ http.ResponseWriter }

func (w *seeOther) WriteHeader(code int) {
	if code == http.StatusFound {
		code = http.StatusSeeOther
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *seeOther) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ── respostas ─────────────────────────────────────────────────────────────────

type page struct {
	Component string `json:"component"`
	Props     Props  `json:"props"`
	URL       string `json:"url"`
	Version   string `json:"version"`
	// Flash fica fora das props, como o cliente v3 espera (page.flash):
	// não vai para o histórico do navegador e dispara o evento "flash".
	Flash map[string]string `json:"flash,omitempty"`
}

// Render responde a página component com props: JSON para o cliente Inertia,
// ou o HTML do RootView na primeira visita.
//
// Valores de props podem ser: um valor comum; func() any ou
// func() (any, error), chamadas só se a prop for enviada; Optional, Always ou
// Parallel. Toda página recebe a prop "errors" (erros de validação do último
// envio, {} se não houver). Mensagens de Flash vão em page.flash
// (usePage().flash no React, usePage().flash no Vue).
func (i *Inertia) Render(ctx *router.Context, component string, props Props) {
	inertiaReq := IsInertia(ctx)
	if inertiaReq && i.versionMismatch(ctx) {
		Location(ctx, ctx.Request.URL.RequestURI())
		return
	}

	merged := Props{}
	for _, fn := range i.shared {
		for k, v := range fn(ctx) {
			merged[k] = v
		}
	}
	for k, v := range props {
		merged[k] = v
	}

	errs, flash := readFlash(ctx)
	if errs == nil {
		errs = map[string]string{}
	}
	merged["errors"] = Always(errs)

	resolved, err := resolve(ctx, merged, partialSelection(ctx, component, inertiaReq))
	if err != nil {
		log.Printf("inertia: %s: %v", component, err)
		ctx.Error(http.StatusInternalServerError)
		return
	}

	pg := page{Component: component, Props: resolved, URL: ctx.Request.URL.RequestURI(), Version: i.Version(), Flash: flash}
	setXSRFCookie(ctx)

	h := ctx.Writer.Header()
	if !strings.Contains(strings.Join(h.Values("Vary"), ","), hInertia) {
		h.Add("Vary", hInertia)
	}
	if inertiaReq {
		h.Set(hInertia, "true")
		ctx.JSON(http.StatusOK, pg)
		return
	}

	// json.Marshal já escapa <, > e & (<…) — o JSON não consegue
	// fechar o <script> nem injetar HTML.
	raw, err := json.Marshal(pg)
	if err != nil {
		log.Printf("inertia: %s: %v", component, err)
		ctx.Error(http.StatusInternalServerError)
		return
	}
	id := template.HTMLEscapeString(i.cfg.ID)
	el := template.HTML(`<script data-page="` + id + `" type="application/json">` + string(raw) + `</script><div id="` + id + `"></div>`)
	render.For(i.cfg.App).Render(ctx, i.cfg.RootView, map[string]any{"inertia": el, "page": pg})
}

// selection descreve uma recarga parcial; nil = página inteira.
type selection struct {
	only   map[string]bool // nil = todas
	except map[string]bool
}

func partialSelection(ctx *router.Context, component string, inertiaReq bool) *selection {
	if !inertiaReq || ctx.Request.Header.Get(hPartialComponent) != component {
		return nil
	}
	s := &selection{}
	if v := ctx.Request.Header.Get(hPartialData); v != "" {
		s.only = splitSet(v)
	}
	if v := ctx.Request.Header.Get(hPartialExcept); v != "" {
		s.except = splitSet(v)
	}
	if s.only == nil && s.except == nil {
		return nil
	}
	return s
}

func splitSet(v string) map[string]bool {
	m := map[string]bool{}
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			m[p] = true
		}
	}
	return m
}

func resolve(ctx *router.Context, props Props, sel *selection) (Props, error) {
	out := make(Props, len(props))
	type par struct {
		key string
		fn  func(context.Context) (any, error)
	}
	var pars []par
	for k, v := range props {
		_, always := v.(alwaysProp)
		_, optional := v.(optionalProp)
		if !always {
			// Optional só vai quando a recarga parcial pede a prop pelo nome.
			if optional && (sel == nil || !sel.only[k]) {
				continue
			}
			if sel != nil && ((sel.only != nil && !sel.only[k]) || sel.except[k]) {
				continue
			}
		}
		switch p := v.(type) {
		case alwaysProp:
			v = p.v
		case optionalProp:
			v = p.fn
		case parallelProp:
			pars = append(pars, par{k, p.fn})
			continue
		}
		val, err := evaluate(v)
		if err != nil {
			return nil, fmt.Errorf("prop %q: %w", k, err)
		}
		out[k] = val
	}
	if len(pars) > 0 {
		results := make([]any, len(pars))
		fns := make([]func(context.Context) error, len(pars))
		for n, p := range pars {
			fns[n] = func(c context.Context) (err error) {
				results[n], err = p.fn(c)
				if err != nil {
					err = fmt.Errorf("prop %q: %w", p.key, err)
				}
				return
			}
		}
		if err := task.All(ctx.Request.Context(), fns...); err != nil {
			return nil, err
		}
		for n, p := range pars {
			out[p.key] = results[n]
		}
	}
	return out, nil
}

func evaluate(v any) (any, error) {
	switch f := v.(type) {
	case func() any:
		return f(), nil
	case func() (any, error):
		return f()
	}
	return v, nil
}

// Location manda o navegador para url com uma visita completa (fora do
// Inertia): 409 + X-Inertia-Location para o cliente Inertia, redirect comum
// para os outros. Use para sites externos ou páginas que não são Inertia.
func Location(ctx *router.Context, url string) {
	if IsInertia(ctx) {
		ctx.Writer.Header().Set(hLocation, url)
		ctx.Writer.WriteHeader(http.StatusConflict)
		return
	}
	http.Redirect(ctx.Writer, ctx.Request, url, http.StatusFound)
}

// Redirect redireciona com o status certo para o método: 303 depois de
// POST/PUT/PATCH/DELETE (o navegador segue com GET), 302 nos outros casos.
func Redirect(ctx *router.Context, url string) {
	code := http.StatusFound
	switch ctx.Request.Method {
	case http.MethodGet, http.MethodHead:
	default:
		code = http.StatusSeeOther
	}
	http.Redirect(ctx.Writer, ctx.Request, url, code)
}

// Back volta para a página de onde a requisição veio (Referer do mesmo host),
// ou para fallback.
func Back(ctx *router.Context, fallback string) {
	Redirect(ctx, backURL(ctx, fallback))
}

func backURL(ctx *router.Context, fallback string) string {
	ref := ctx.Request.Referer()
	if ref == "" {
		return fallback
	}
	u, err := url.Parse(ref)
	if err != nil || (u.Host != "" && u.Host != ctx.Request.Host) {
		return fallback
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.RequestURI()
}

// setXSRFCookie expõe o token CSRF assinado no cookie XSRF-TOKEN, que o
// cliente HTTP do Inertia lê e devolve no cabeçalho X-XSRF-TOKEN (aceito pelo
// middleware CSRF). É o mesmo valor que {{ csrf_token }} já coloca no HTML da
// página — legível por JavaScript nos dois casos, então não enfraquece nada;
// o cookie de verdade (__Host-kyrux_csrf) continua HttpOnly. Só é escrito
// quando muda.
func setXSRFCookie(ctx *router.Context) {
	tok := csrf.TokenFor(ctx)
	if tok == "" {
		return
	}
	if c, err := ctx.Request.Cookie(csrf.XSRFCookieName); err == nil && c.Value == tok {
		return
	}
	http.SetCookie(ctx.Writer, &http.Cookie{
		Name:     csrf.XSRFCookieName,
		Value:    tok,
		Path:     "/",
		Secure:   session.SecureDefault(),
		SameSite: http.SameSiteStrictMode,
	})
}
