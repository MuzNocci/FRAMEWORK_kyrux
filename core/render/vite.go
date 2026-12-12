package render

// Integração com o Vite (React, Vue, Svelte, TypeScript, Tailwind…).
//
// {{ vite "painel" "src/app.tsx" }} gera as tags <script>/<link> do entry:
//
//   - development com o servidor do Vite rodando (arquivo
//     apps/<app>/statics/build/hot, escrito pelo plugin do vite.config.ts que
//     o startapp --react/--vue gera): aponta para o servidor do Vite, com HMR;
//   - nos outros casos: lê o manifest do build (apps/<app>/statics/build/
//     .vite/manifest.json) e aponta para os arquivos com hash.
//
// Custo por página em produção: zero leitura de disco — o manifest é lido uma
// vez por app e as tags de cada entry ficam em cache. Em development o
// manifest é relido só quando o arquivo muda (data/tamanho).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type viteChunk struct {
	File    string   `json:"file"`
	Src     string   `json:"src"`
	IsEntry bool     `json:"isEntry"`
	Imports []string `json:"imports"`
	CSS     []string `json:"css"`
}

type viteManifest struct {
	chunks  map[string]viteChunk
	version string // 16 hexas do SHA-256 do manifest — muda a cada build
	modTime time.Time
	size    int64

	tagsMu sync.RWMutex
	tags   map[string]template.HTML // entry → tags prontas
}

var viteManifests sync.Map // app → *viteManifest

func viteBuildDir(app string) string {
	return filepath.Join(AppsDir, app, "statics", "build")
}

func viteManifestPath(app string) string {
	dir := viteBuildDir(app)
	p := filepath.Join(dir, ".vite", "manifest.json") // Vite 5+
	if isFile(p) {
		return p
	}
	return filepath.Join(dir, "manifest.json") // Vite 4 ou build.manifest com caminho próprio
}

// viteHotURL devolve a URL do servidor de desenvolvimento do Vite quando o
// arquivo "hot" existe — só em development: em produção um "hot" esquecido
// no disco nunca desvia os assets para localhost.
func viteHotURL(app string) string {
	if !isDebug() {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(viteBuildDir(app), "hot"))
	if err != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(string(b)), "/")
}

func loadViteManifest(app string) (*viteManifest, error) {
	if v, ok := viteManifests.Load(app); ok && !isDebug() {
		return v.(*viteManifest), nil
	}
	path := viteManifestPath(app)
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("vite: manifest não encontrado em %s — rode \"npm run build\" em apps/%s/frontend (ou \"npm run dev\" em development)", path, app)
	}
	if v, ok := viteManifests.Load(app); ok {
		m := v.(*viteManifest)
		if m.modTime.Equal(st.ModTime()) && m.size == st.Size() {
			return m, nil
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	chunks := map[string]viteChunk{}
	if err := json.Unmarshal(raw, &chunks); err != nil {
		return nil, fmt.Errorf("vite: manifest inválido em %s: %w", path, err)
	}
	sum := sha256.Sum256(raw)
	m := &viteManifest{
		chunks: chunks, version: hex.EncodeToString(sum[:8]),
		modTime: st.ModTime(), size: st.Size(), tags: map[string]template.HTML{},
	}
	viteManifests.Store(app, m)
	return m, nil
}

// ViteVersion devolve a versão dos assets do app (hash do manifest do build),
// ou "" sem build. Usada pelo Inertia para recarregar a página inteira quando
// um deploy troca o JavaScript.
func ViteVersion(app string) string {
	m, err := loadViteManifest(app)
	if err != nil {
		return ""
	}
	return m.version
}

// ViteTags devolve as tags HTML dos entries do app (mesmo resultado de
// {{ vite app entries... }}).
func ViteTags(app string, entries ...string) (template.HTML, error) {
	if hot := viteHotURL(app); hot != "" {
		return viteDevTags(hot, entries), nil
	}
	m, err := loadViteManifest(app)
	if err != nil {
		return "", err
	}
	key := strings.Join(entries, "\x00")
	m.tagsMu.RLock()
	t, ok := m.tags[key]
	m.tagsMu.RUnlock()
	if ok {
		return t, nil
	}
	t, err = m.build(app, entries)
	if err != nil {
		return "", err
	}
	m.tagsMu.Lock()
	m.tags[key] = t
	m.tagsMu.Unlock()
	return t, nil
}

func viteDevTags(hot string, entries []string) template.HTML {
	var b strings.Builder
	esc := html.EscapeString(hot)
	for _, e := range entries {
		if isReactEntry(e) {
			// preâmbulo do @vitejs/plugin-react (Fast Refresh). Inline só em
			// development, onde a CSP de produção não é enviada.
			b.WriteString(`<script type="module">import RefreshRuntime from "` + esc + `/@react-refresh";RefreshRuntime.injectIntoGlobalHook(window);window.$RefreshReg$=()=>{};window.$RefreshSig$=()=>(t)=>t;window.__vite_plugin_react_preamble_installed__=true;</script>`)
			break
		}
	}
	b.WriteString(`<script type="module" src="` + esc + `/@vite/client"></script>`)
	for _, e := range entries {
		b.WriteString(`<script type="module" src="` + esc + "/" + html.EscapeString(strings.TrimLeft(e, "/")) + `"></script>`)
	}
	return template.HTML(b.String())
}

func isReactEntry(e string) bool {
	return strings.HasSuffix(e, ".jsx") || strings.HasSuffix(e, ".tsx")
}

func (m *viteManifest) build(app string, entries []string) (template.HTML, error) {
	base := "/statics/" + app + "/build/"
	var css, preload, scripts []string
	seenCSS := map[string]bool{}
	seenImp := map[string]bool{}
	var walk func(key string, entry bool) error
	walk = func(key string, entry bool) error {
		c, ok := m.chunks[key]
		if !ok {
			return fmt.Errorf("vite: %q não está no manifest do app %s — confira rollupOptions.input no vite.config", key, app)
		}
		for _, f := range c.CSS {
			if !seenCSS[f] {
				seenCSS[f] = true
				css = append(css, f)
			}
		}
		for _, imp := range c.Imports {
			if seenImp[imp] {
				continue
			}
			seenImp[imp] = true
			if err := walk(imp, false); err != nil {
				return err
			}
			if ic, ok := m.chunks[imp]; ok {
				preload = append(preload, ic.File)
			}
		}
		if entry {
			if strings.HasSuffix(c.File, ".css") {
				if !seenCSS[c.File] {
					seenCSS[c.File] = true
					css = append(css, c.File)
				}
			} else {
				scripts = append(scripts, c.File)
			}
		}
		return nil
	}
	for _, e := range entries {
		if err := walk(strings.TrimLeft(e, "/"), true); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	for _, f := range css {
		b.WriteString(`<link rel="stylesheet" href="` + html.EscapeString(base+f) + `">`)
	}
	for _, f := range preload {
		b.WriteString(`<link rel="modulepreload" href="` + html.EscapeString(base+f) + `">`)
	}
	for _, f := range scripts {
		b.WriteString(`<script type="module" src="` + html.EscapeString(base+f) + `"></script>`)
	}
	return template.HTML(b.String()), nil
}

func init() {
	// {{ vite "app" "src/app.tsx" }} — ver ViteTags.
	templateFuncs["vite"] = func(app string, entries ...string) (template.HTML, error) {
		return ViteTags(app, entries...)
	}
}
