// Package views contém as views do app "initial": a página inicial e as páginas
// de erro do projeto. routes.go só mapeia caminho → handler.
package views

import (
	"kyrux/core/bootstrap"
	kyerrors "kyrux/core/errors"
	"kyrux/core/render"
	"kyrux/core/router"
	"log"
	"net/http"
	"strconv"
)

const app = "initial"

// HomeView serve a página inicial (templates/home.html).
func HomeView(fw *bootstrap.Framework) router.HandlerFunc {
	return func(ctx *router.Context) {
		render.For(app).Render(ctx, "home.html", map[string]any{
			"debug": fw.Settings.App.Debug,
		})
	}
}

// ErrorsIndexView lista os códigos com página de erro para pré-visualizar.
func ErrorsIndexView(fw *bootstrap.Framework) router.HandlerFunc {
	return func(ctx *router.Context) {
		render.For(app).Render(ctx, "errors/index.html", map[string]any{
			"codes": kyerrors.Codes(),
			"base":  router.Resolve("initial_errors"),
		})
	}
}

// ErrorPreviewView mostra a página de erro do projeto para o código da URL,
// inclusive em development (onde os erros reais mostram a página de debug).
func ErrorPreviewView(fw *bootstrap.Framework) router.HandlerFunc {
	return func(ctx *router.Context) {
		code, ok := ctx.ParamInt("code")
		if !ok || code < 400 || code > 599 {
			ctx.Error(http.StatusNotFound)
			return
		}
		writeErrorPage(ctx.Writer, code)
	}
}

// RegisterErrorPages troca as páginas de erro do framework pelas do projeto
// (templates/errors/error.html) — só fora de development, para não esconder
// a página de debug (rotas registradas, stack trace) durante o desenvolvimento.
func RegisterErrorPages(fw *bootstrap.Framework) {
	if fw.Settings.App.Debug {
		return
	}
	for _, code := range kyerrors.Codes() {
		kyerrors.Set(code, func(w http.ResponseWriter, r *http.Request) {
			writeErrorPage(w, code)
		})
	}
}

// writeErrorPage renderiza templates/errors/error.html com o status do código.
// Se o template falhar, cai no texto simples: a página de erro nunca pode
// virar um segundo erro.
func writeErrorPage(w http.ResponseWriter, code int) {
	title, message := kyerrors.Info(code)
	html, err := render.Partial(app, "errors/error.html", map[string]any{
		"code":    strconv.Itoa(code),
		"title":   title,
		"message": message,
	})
	if err != nil {
		log.Printf("initial: página de erro %d: %v", code, err)
		http.Error(w, http.StatusText(code), code)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(html)))
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	w.Write([]byte(html))
}
