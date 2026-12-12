package render

import (
	"bytes"
	"fmt"
	"kyrux/core/router"
	"log"
	"net/http"
	"strconv"

	kyerrors "kyrux/core/errors"
)

// Fragmentos: renderizar só um bloco de um template — a página inteira
// continua sendo um template só, e a resposta parcial (htmx, fetch, realtime)
// reaproveita o mesmo HTML, sem duplicar o trecho num arquivo à parte.
//
//	{% block "linhas" %}{{ range .produtos }}<tr>…</tr>{{ end }}{% endblock %}
//
//	render.For("loja").Fragment(ctx, "produtos.html", "linhas", dados)
//	html, err := render.PartialBlock("loja", "produtos.html", "linhas", dados)
//
// O bloco recebe os mesmos dados (e processadores) da página. Diferente de
// Render, a resposta não recebe o script do realtime: um fragmento é inserido
// numa página que já o tem.

// Fragment responde só o bloco block do template tmpl.
func (r *Renderer) Fragment(ctx *router.Context, tmpl, block string, data map[string]any) {
	merged := mergedPool.Get().(map[string]any)
	clear(merged)
	gid := setCurrentCtx(ctx)
	for _, p := range r.processors {
		for k, v := range p(ctx) {
			merged[k] = v
		}
	}
	for k, v := range data {
		merged[k] = v
	}
	s, err := r.engine.renderBlock(tmpl, block, merged)
	clearCurrentCtx(gid)
	mergedPool.Put(merged)
	if err != nil {
		log.Printf("render: %v", err)
		if isDebug() {
			kyerrors.RenderPanic(ctx.Writer, ctx.Request, parseTemplateError(err, r.engine), nil)
		} else {
			kyerrors.RenderPanic(ctx.Writer, ctx.Request, err, nil)
		}
		return
	}
	h := ctx.Writer.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(s)))
	ctx.Writer.WriteHeader(http.StatusOK)
	ctx.Writer.Write([]byte(s))
}

// PartialBlock renderiza o bloco block do template tmpl para string — o
// equivalente de Partial para um trecho de página (ex: enviar só as linhas
// novas de uma tabela com fw.Realtime.Replace).
func PartialBlock(appName, tmpl, block string, data map[string]any) (string, error) {
	return For(appName).engine.renderBlock(tmpl, block, data)
}

func (e *Engine) renderBlock(tmpl, block string, data any) (string, error) {
	if isDebug() {
		e.mu.Lock()
		err := e.reload()
		e.mu.Unlock()
		if err != nil {
			return "", err
		}
		e.mu.RLock()
		defer e.mu.RUnlock()
	}
	ce := e.compiled[tmpl]
	if ce == nil {
		return "", fmt.Errorf("template '%s' não encontrado", tmpl)
	}
	if ce.set.Lookup(block) == nil {
		return "", fmt.Errorf("template '%s': bloco '%s' não encontrado", tmpl, block)
	}
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	err := ce.set.ExecuteTemplate(buf, block, data)
	s := buf.String()
	bufPool.Put(buf)
	return s, err
}
