// Package initial traz as páginas iniciais do framework: a página de boas-vindas
// em "/" e as páginas de erro do projeto, ambas em templates editáveis
// (apps/initial/templates). Remova o app com "go run main.go removeapp initial"
// quando o projeto tiver as próprias páginas — sem ele, o framework volta a
// servir a página de boas-vindas e as páginas de erro embutidas.
package initial

import (
	"kyrux/apps/initial/views"
	"kyrux/core/bootstrap"
	"kyrux/core/router"
)

func init() {
	bootstrap.RegisterApp("initial", Register)
}

func Register(r *router.Router, fw *bootstrap.Framework) {
	router.Include(r, []router.URLPattern{
		router.Path("GET", "/", views.HomeView(fw), "initial_home"),
		router.Path("GET", "/initial/errors/", views.ErrorsIndexView(fw), "initial_errors"),
		router.Path("GET", "/initial/errors/<code:int>/", views.ErrorPreviewView(fw), "initial_error_preview"),
	})

	views.RegisterErrorPages(fw)
}
