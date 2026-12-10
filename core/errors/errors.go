package errors

import (
	"bytes"
	_ "embed"
	"fmt"
	"html"
	"html/template"
	"kyrux/core/environment"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

//go:embed error.html
var errorHTML string

//go:embed debug.html
var debugHTML string

var (
	tpl      = template.Must(template.New("error").Parse(errorHTML))
	debugTpl = template.Must(template.New("debug").Funcs(template.FuncMap{
		"lbrace": func() string { return "{{" },
		"rbrace": func() string { return "}}" },
	}).Parse(debugHTML))
)

var debugMode atomic.Bool

func SetDebug(v bool) { debugMode.Store(v) }

var atomicAppName, atomicVersion atomic.Value

// pageCache guarda as páginas de erro de produção já renderizadas, por código
// HTTP — a página é estática por código (AppName/Version são fixos no boot).
// Sem o cache, um flood de 404 custa ~8× uma rota válida (re-render por hit).
var pageCache sync.Map // int → []byte

func SetApp(name, version string) {
	atomicAppName.Store(name)
	atomicVersion.Store(version)
	pageCache.Clear() // invalida páginas renderizadas com dados antigos
}

func getAppName() string {
	if v, _ := atomicAppName.Load().(string); v != "" {
		return v
	}
	return environment.GetOr("APP_NAME", "KYRUX")
}

func getVersion() string {
	if v, _ := atomicVersion.Load().(string); v != "" {
		return v
	}
	return environment.GetOr("APP_VERSION", "0.1.0")
}

// RouteEntry representa uma rota registrada, exibida na debug page de 404.
type RouteEntry struct {
	Method string
	Path   string
}

// routeListFunc é preenchida pelo bootstrap para evitar import cycle com o router.
var routeListFunc func() []RouteEntry

func SetRouteListFunc(f func() []RouteEntry) { routeListFunc = f }

type pageData struct {
	Code    int
	Title   string
	Message string
	AppName string
	Version string
}

type debugData struct {
	AppName  string
	Version  string
	Code     int
	Title    string
	Method   string
	Path     string
	Error    string
	Stack    template.HTML
	Routes   []RouteEntry
	TplError *TemplateError
}

// TemplateError descreve um erro de template com localização precisa.
// Preenchido pelo pacote render e renderizado pela debug page.
type TemplateError struct {
	Kind    string // "missing_dot" | "missing_key" | "syntax"
	File    string // nome do arquivo de template
	Line    int    // linha onde o erro ocorreu (1-based)
	VarName string // nome da variável envolvida
	Raw     string // mensagem original do Go template engine
	Snippet []SnippetLine
}

// SnippetLine representa uma linha do template exibida no contexto do erro.
type SnippetLine struct {
	Number  int
	Content string
	IsError bool
}

var catalog = map[int][2]string{
	400: {"Bad Request", "A requisição enviada é inválida ou malformada."},
	401: {"Não autorizado", "Autenticação é necessária para acessar este recurso."},
	403: {"Acesso negado", "Você não tem permissão para acessar este recurso."},
	404: {"Página não encontrada", "O recurso solicitado não existe ou foi removido."},
	405: {"Método não permitido", "O método HTTP utilizado não é suportado para esta rota."},
	408: {"Tempo esgotado", "A requisição demorou demais para ser concluída."},
	409: {"Conflito", "A requisição conflita com o estado atual do recurso."},
	422: {"Entidade inválida", "Os dados enviados não puderam ser processados."},
	429: {"Muitas requisições", "Você enviou requisições demais. Tente novamente em instantes."},
	500: {"Erro interno", "Ocorreu um erro inesperado no servidor."},
	502: {"Gateway inválido", "O servidor recebeu uma resposta inválida do serviço de origem."},
	503: {"Serviço indisponível", "O servidor está temporariamente fora do ar."},
	504: {"Timeout de gateway", "O servidor de origem demorou demais para responder."},
}

// Info devolve o título e a mensagem padrão do código HTTP — os mesmos da
// página de erro do framework. Serve para páginas de erro do projeto
// (errors.Set) mostrarem os textos sem duplicar o catálogo.
func Info(code int) (title, message string) {
	if defs, ok := catalog[code]; ok {
		return defs[0], defs[1]
	}
	return http.StatusText(code), "Ocorreu um erro inesperado."
}

// Codes lista, em ordem crescente, os códigos HTTP com texto no catálogo.
func Codes() []int {
	codes := make([]int, 0, len(catalog))
	for c := range catalog {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	return codes
}

var (
	mu       sync.RWMutex
	handlers = map[int]http.HandlerFunc{}
)

// Set registra um handler personalizado para o código HTTP informado.
// Set(code, nil) remove o registro e volta à página padrão.
func Set(code int, h http.HandlerFunc) {
	mu.Lock()
	if h == nil {
		delete(handlers, code)
	} else {
		handlers[code] = h
	}
	mu.Unlock()
}

// Handler devolve o handler personalizado registrado com Set para o código.
// Usado por quem gera erros fora de Render (ex.: o middleware de CSRF) para
// respeitar a página do projeto quando ela existir.
func Handler(code int) (http.HandlerFunc, bool) {
	mu.RLock()
	h, ok := handlers[code]
	mu.RUnlock()
	return h, ok
}

// Render serve a página de erro. Em development mostra a debug page; em production a página estilizada.
func Render(w http.ResponseWriter, r *http.Request, code int) {
	if h, ok := Handler(code); ok {
		h(w, r)
		return
	}
	if debugMode.Load() {
		renderDebugHTTP(w, r, code)
		return
	}
	renderDefault(w, code)
}

// RenderPanic serve a debug page (development) ou erro 500 (production) a partir de um panic.
func RenderPanic(w http.ResponseWriter, r *http.Request, recovered any, stack []byte) {
	if debugMode.Load() {
		renderDebugPanic(w, r, recovered, stack)
		return
	}
	// Produção: o visitante vê só a página 500, mas o erro fica no log (sem
	// corpo nem query da requisição, que podem conter dados pessoais) para
	// investigação e detecção de abuso.
	log.Printf("kyrux: panic em %s %s: %v\n%s", r.Method, r.URL.Path, recovered, stack)
	if h, ok := Handler(http.StatusInternalServerError); ok {
		// A página personalizada (Set(500, …)) não pode derrubar o tratamento
		// do erro: se ela mesma falhar, cai na página padrão.
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("kyrux: página 500 personalizada falhou: %v", rec)
				renderDefault(w, http.StatusInternalServerError)
			}
		}()
		h(w, r)
		return
	}
	renderDefault(w, http.StatusInternalServerError)
}

func renderDefault(w http.ResponseWriter, code int) {
	body, ok := cachedPage(code)
	if !ok {
		http.Error(w, http.StatusText(code), code)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	w.Write(body)
}

// cachedPage devolve a página de erro do código, renderizando-a na primeira
// utilização e servindo os bytes prontos nas seguintes.
func cachedPage(code int) ([]byte, bool) {
	if b, ok := pageCache.Load(code); ok {
		return b.([]byte), true
	}
	defs, ok := catalog[code]
	if !ok {
		defs = [2]string{http.StatusText(code), "Ocorreu um erro inesperado."}
	}
	d := pageData{
		Code:    code,
		Title:   defs[0],
		Message: defs[1],
		AppName: getAppName(),
		Version: getVersion(),
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, d); err != nil {
		return nil, false
	}
	body := bytes.Clone(buf.Bytes())
	pageCache.Store(code, body)
	return body, true
}

func renderDebugHTTP(w http.ResponseWriter, r *http.Request, code int) {
	defs, ok := catalog[code]
	if !ok {
		defs = [2]string{http.StatusText(code), ""}
	}
	d := debugData{
		AppName: getAppName(),
		Version: getVersion(),
		Code:    code,
		Title:   defs[0],
		Method:  r.Method,
		Path:    r.URL.Path,
	}
	if code == http.StatusNotFound && routeListFunc != nil {
		d.Routes = routeListFunc()
	}
	writeDebug(w, code, d)
}

func renderDebugPanic(w http.ResponseWriter, r *http.Request, recovered any, stack []byte) {
	d := debugData{
		AppName: getAppName(),
		Version: getVersion(),
		Method:  r.Method,
		Path:    r.URL.Path,
		Stack:   formatStack(stack),
	}
	if te, ok := recovered.(*TemplateError); ok {
		d.TplError = te
		d.Error = te.Raw
	} else {
		d.Error = fmt.Sprintf("%v", recovered)
	}
	writeDebug(w, http.StatusInternalServerError, d)
}

func writeDebug(w http.ResponseWriter, code int, d debugData) {
	var buf bytes.Buffer
	if err := debugTpl.Execute(&buf, d); err != nil {
		http.Error(w, fmt.Sprintf("erro: %v", d.Error), code)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

func formatStack(stack []byte) template.HTML {
	if len(stack) == 0 {
		return ""
	}
	lines := strings.Split(string(stack), "\n")
	var sb strings.Builder
	for _, line := range lines {
		escaped := html.EscapeString(line)
		switch {
		case strings.Contains(line, ".go:"):
			if strings.Contains(line, "/apps/") || strings.Contains(line, "main.go") {
				sb.WriteString(`<span class="user">` + escaped + "</span>\n")
			} else {
				sb.WriteString(`<span class="file">` + escaped + "</span>\n")
			}
		case strings.Contains(line, "(") && !strings.HasPrefix(line, "\t"):
			sb.WriteString(`<span class="fn">` + escaped + "</span>\n")
		default:
			sb.WriteString(escaped + "\n")
		}
	}
	return template.HTML(sb.String())
}
