package router

import (
	"strings"
	"sync"
)

type URLPattern struct {
	Method string
	Path   string
	View   HandlerFunc
	Name   string
	// Children: rotas de um Group (já com prefixo e middlewares aplicados).
	Children []URLPattern
}

var (
	registryMu  sync.RWMutex
	urlRegistry = map[string]string{}
)

// Resolve retorna o path associado ao nome da rota, ou "#" se não encontrado.
func Resolve(name string) string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	if path, ok := urlRegistry[name]; ok {
		return path
	}
	return "#"
}

func Path(method, path string, view HandlerFunc, name string) URLPattern {
	return URLPattern{Method: method, Path: path, View: view, Name: name}
}

func Include(r *Router, patterns []URLPattern) {
	registryMu.Lock()
	for _, p := range flatten(patterns) {
		r.Handle(p.Method+" "+p.Path, p.View)
		if p.Name != "" {
			// Rota com domínio ("site.com/rota/"): o url devolve só o caminho.
			urlRegistry[p.Name] = displayPath(semHost(convertPattern(p.Path)))
		}
	}
	registryMu.Unlock()
}

// Get, Post, Put, Patch e Delete são atalhos para Path com o método fixo.
func Get(path string, view HandlerFunc, name string) URLPattern { return Path("GET", path, view, name) }
func Post(path string, view HandlerFunc, name string) URLPattern {
	return Path("POST", path, view, name)
}
func Put(path string, view HandlerFunc, name string) URLPattern { return Path("PUT", path, view, name) }
func Patch(path string, view HandlerFunc, name string) URLPattern {
	return Path("PATCH", path, view, name)
}
func Delete(path string, view HandlerFunc, name string) URLPattern {
	return Path("DELETE", path, view, name)
}

// Group aplica um prefixo de caminho e middlewares a um conjunto de rotas.
// Grupos podem ser aninhados; os middlewares do grupo rodam depois dos
// globais (r.Use) e antes da view, na ordem em que foram passados.
//
//	router.Include(r, []router.URLPattern{
//	    router.Get("/", views.Home, "home"),
//	    router.Group("/api/v1", []router.URLPattern{
//	        router.Get("/pedidos/", views.Pedidos, "api_pedidos"),
//	        router.Post("/pedidos/", views.CriarPedido, "api_pedido_criar"),
//	        router.Group("/admin", []router.URLPattern{
//	            router.Get("/relatorio/", views.Relatorio, "api_relatorio"),
//	        }, exigeAdmin),
//	    }, secmiddleware.RequireAuth(fw.Auth)),
//	})
//
// O prefixo pode levar domínio ("api.site.com/v1"): as rotas do grupo
// passam a valer só nesse host.
func Group(prefix string, patterns []URLPattern, mws ...MiddlewareFunc) URLPattern {
	flat := flatten(patterns)
	out := make([]URLPattern, 0, len(flat))
	for _, p := range flat {
		view := p.View
		for i := len(mws) - 1; i >= 0; i-- {
			view = mws[i](view)
		}
		p.View = view
		p.Path = joinPrefix(prefix, p.Path)
		out = append(out, p)
	}
	return URLPattern{Children: out}
}

// flatten expande os grupos (Children) numa lista simples de rotas.
func flatten(patterns []URLPattern) []URLPattern {
	out := make([]URLPattern, 0, len(patterns))
	for _, p := range patterns {
		if p.Children != nil {
			out = append(out, flatten(p.Children)...)
			continue
		}
		out = append(out, p)
	}
	return out
}

// joinPrefix junta prefixo e caminho sem barras duplicadas. Prefixo com
// domínio ("site.com/api") vale para caminhos sem domínio.
func joinPrefix(prefix, path string) string {
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" {
		return path
	}
	host, rest := "", path
	if !strings.HasPrefix(path, "/") {
		if i := strings.Index(path, "/"); i >= 0 {
			host, rest = path[:i], path[i:]
		}
	}
	if host != "" {
		return host + prefix + rest // rota já tem domínio: prefixo só no caminho
	}
	if !strings.HasPrefix(prefix, "/") && !strings.Contains(prefix, ".") {
		prefix = "/" + prefix
	}
	return prefix + rest
}
