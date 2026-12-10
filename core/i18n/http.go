package i18n

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"kyrux/core/render"
	"kyrux/core/router"
)

const (
	CookieName = "kyrux_lang"
	ctxKey     = "i18n.locale"
)

// supported reporta se há traduções para lang (ou para a língua base).
func supported(lang string) (string, bool) {
	c := canonical(lang)
	mu.RLock()
	defer mu.RUnlock()
	if _, ok := catalogs[c]; ok {
		return c, true
	}
	base := strings.SplitN(c, "-", 2)[0]
	if _, ok := catalogs[base]; ok {
		return base, true
	}
	for l := range catalogs { // "pt" pedido, "pt-BR" carregado
		if strings.SplitN(l, "-", 2)[0] == base {
			return l, true
		}
	}
	return "", false
}

// Detect escolhe o idioma da requisição: ?lang=, cookie, Accept-Language.
func Detect(r *http.Request) string {
	if l, ok := supported(r.URL.Query().Get("lang")); ok && r.URL.Query().Get("lang") != "" {
		return l
	}
	if c, err := r.Cookie(CookieName); err == nil {
		if l, ok := supported(c.Value); ok {
			return l
		}
	}
	for _, l := range acceptLanguages(r.Header.Get("Accept-Language")) {
		if s, ok := supported(l); ok {
			return s
		}
	}
	return Default()
}

// acceptLanguages ordena "pt-BR,pt;q=0.9,en;q=0.8" por preferência.
func acceptLanguages(h string) []string {
	type lq struct {
		l string
		q float64
	}
	var out []lq
	for _, part := range strings.Split(h, ",") {
		l, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if l == "" || l == "*" {
			continue
		}
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				q = f
			}
		}
		out = append(out, lq{l, q})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].q > out[j].q })
	langs := make([]string, len(out))
	for i, x := range out {
		langs[i] = x.l
	}
	return langs
}

// Middleware detecta o idioma e o guarda no ctx. Com ?lang= válido, grava o
// cookie para as próximas requisições.
func Middleware(next router.HandlerFunc) router.HandlerFunc {
	return func(ctx *router.Context) {
		lang := Detect(ctx.Request)
		if q := ctx.Request.URL.Query().Get("lang"); q != "" {
			if l, ok := supported(q); ok {
				http.SetCookie(ctx.Writer, &http.Cookie{Name: CookieName, Value: l, Path: "/", MaxAge: 365 * 24 * 3600,
					HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: ctx.Request.TLS != nil})
			}
		}
		ctx.Set(ctxKey, lang)
		next(ctx)
	}
}

// Locale devolve o idioma da requisição (o padrão se o middleware não rodou).
func Locale(ctx *router.Context) string {
	if ctx != nil {
		if v, ok := ctx.Get(ctxKey); ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return Default()
}

// TCtx e ChoiceCtx traduzem no idioma da requisição.
func TCtx(ctx *router.Context, key string, args ...any) string { return T(Locale(ctx), key, args...) }
func ChoiceCtx(ctx *router.Context, key string, n int, args ...any) string {
	return Choice(Locale(ctx), key, n, args...)
}

// InstallTemplateFuncs registra t, tc e locale nos templates.
func InstallTemplateFuncs() {
	render.AddFunc("t", func(key string, args ...any) string { return TCtx(render.GetCurrentCtx(), key, args...) })
	render.AddFunc("tc", func(key string, n int, args ...any) string {
		return ChoiceCtx(render.GetCurrentCtx(), key, n, args...)
	})
	render.AddFunc("locale", func() string { return Locale(render.GetCurrentCtx()) })
}
