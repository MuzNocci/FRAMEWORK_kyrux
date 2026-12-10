// Package test traz as páginas iniciais do framework: a página de boas-vindas
// em "/" e as páginas de erro do projeto, ambas em templates editáveis
// (apps/test/templates). Remova o app com "go run main.go removeapp test"
// quando o projeto tiver as próprias páginas — sem ele, o framework volta a
// servir a página de boas-vindas e as páginas de erro embutidas.
package test

import (
	"kyrux/apps/test/views"
	"kyrux/core/bootstrap"
	"kyrux/core/router"
)

func init() {
	bootstrap.RegisterApp("test", Register)
}

func Register(r *router.Router, fw *bootstrap.Framework) {
	router.Include(r, []router.URLPattern{
		router.Path("GET", "/", views.HomeView(fw), "test_home"),
		router.Path("GET", "/test/errors/", views.ErrorsIndexView(fw), "test_errors"),
		router.Path("GET", "/test/errors/<code:int>/", views.ErrorPreviewView(fw), "test_error_preview"),
	})

	views.RegisterErrorPages(fw)
}
