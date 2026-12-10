package render

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── versão automática (?v=<hash>) ─────────────────────────────────────────────

type verEntry struct {
	ver     string
	modTime time.Time
	size    int64
}

var staticVersions sync.Map // caminho servido ("/app/styles/x.css") → verEntry

// resolveStatic devolve o arquivo em disco para um caminho de /statics/ —
// mesma regra do multiStatic: primeiro statics/ da raiz, depois
// apps/<app>/statics/<resto>. "" se não existir ou sair da pasta.
func resolveStatic(appsDir, name string) string {
	clean := path.Clean("/" + name)
	if strings.Contains(clean, "..") {
		return ""
	}
	rel := strings.TrimPrefix(clean, "/")
	if rel == "" {
		return ""
	}
	if p := filepath.Join("statics", filepath.FromSlash(rel)); isFile(p) {
		return p
	}
	app, sub, ok := strings.Cut(rel, "/")
	if !ok || app == "" {
		return ""
	}
	if p := filepath.Join(appsDir, app, "statics", filepath.FromSlash(sub)); isFile(p) {
		return p
	}
	return ""
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// staticVersion devolve os 10 primeiros hexas do SHA-256 do arquivo, ou ""
// se ele não existir. Calculado uma vez por arquivo (e de novo só se a data
// ou o tamanho mudarem): {{ statics }} pode ser chamado em toda página sem
// reler o arquivo.
func staticVersion(name string) string {
	file := resolveStatic(AppsDir, name)
	if file == "" {
		return ""
	}
	st, err := os.Stat(file)
	if err != nil {
		return ""
	}
	if v, ok := staticVersions.Load(name); ok {
		e := v.(verEntry)
		if e.modTime.Equal(st.ModTime()) && e.size == st.Size() {
			return e.ver
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	ver := hex.EncodeToString(h.Sum(nil))[:10]
	staticVersions.Store(name, verEntry{ver: ver, modTime: st.ModTime(), size: st.Size()})
	return ver
}

// staticURL monta "/statics/<partes>" e acrescenta ?v=<hash> quando o
// arquivo existe — o navegador e a CDN podem guardar o arquivo para sempre
// (Cache-Control immutable), e um deploy que muda o conteúdo muda a URL.
func staticURL(parts ...string) string {
	var sb strings.Builder
	sb.WriteString("/statics")
	for _, part := range parts {
		if part != "" {
			sb.WriteString("/")
			sb.WriteString(strings.Trim(part, "/"))
		}
	}
	u := sb.String()
	if v := staticVersion(strings.TrimPrefix(u, "/statics")); v != "" {
		u += "?v=" + v
	}
	return u
}

// ── gzip dos estáticos ────────────────────────────────────────────────────────

// maxGzipFile e maxGzipCache limitam a compressão em memória dos estáticos:
// arquivos maiores que maxGzipFile vão sem compressão (a não ser que exista
// um .gz pronto ao lado), e o total guardado não passa de maxGzipCache.
const (
	maxGzipFile  = 2 << 20
	maxGzipCache = 64 << 20
)

type gzEntry struct {
	data    []byte
	modTime time.Time
	size    int64
}

var (
	gzMu    sync.Mutex
	gzCache = map[string]gzEntry{}
	gzTotal int
)

var compressibleExt = map[string]bool{
	".css": true, ".js": true, ".mjs": true, ".json": true, ".svg": true,
	".html": true, ".txt": true, ".xml": true, ".map": true, ".wasm": true,
	".ico": true, ".webmanifest": true,
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") && !strings.Contains(strings.ReplaceAll(q, " ", ""), "q=0") {
			return true
		}
	}
	return false
}

// serveGzipped tenta servir o arquivo comprimido: o "<arquivo>.gz" do disco
// (gerado no build, com o nível que o projeto quiser) ou uma versão
// comprimida uma vez e guardada em memória. false = sirva o original.
func serveGzipped(w http.ResponseWriter, r *http.Request, appsDir, name string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if !acceptsGzip(r) || r.Header.Get("Range") != "" {
		return false
	}
	file := resolveStatic(appsDir, name)
	if file == "" {
		return false
	}
	ext := strings.ToLower(filepath.Ext(file))
	if !compressibleExt[ext] {
		return false
	}
	st, err := os.Stat(file)
	if err != nil {
		return false
	}

	var body io.ReadSeeker
	if gz, err := os.Open(file + ".gz"); err == nil {
		defer gz.Close()
		if gst, err := gz.Stat(); err == nil && !gst.ModTime().Before(st.ModTime()) {
			body = gz
		}
	}
	if body == nil {
		data, ok := gzipCached(file, st)
		if !ok {
			return false
		}
		body = bytes.NewReader(data)
	}

	h := w.Header()
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		ct = "application/octet-stream"
	}
	h.Set("Content-Type", ct)
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	h.Set("ETag", `"`+strconv.FormatInt(st.ModTime().UnixNano(), 36)+"-"+strconv.FormatInt(st.Size(), 36)+`-gz"`)
	http.ServeContent(w, r, "", st.ModTime(), body)
	return true
}

func gzipCached(file string, st os.FileInfo) ([]byte, bool) {
	if st.Size() > maxGzipFile {
		return nil, false
	}
	gzMu.Lock()
	if e, ok := gzCache[file]; ok && e.modTime.Equal(st.ModTime()) && e.size == st.Size() {
		gzMu.Unlock()
		return e.data, true
	}
	gzMu.Unlock()

	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, false
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Write(raw)
	zw.Close()
	if buf.Len() >= len(raw) {
		return nil, false // não compensa
	}
	data := buf.Bytes()

	gzMu.Lock()
	defer gzMu.Unlock()
	if old, ok := gzCache[file]; ok {
		gzTotal -= len(old.data)
	}
	if gzTotal+len(data) > maxGzipCache {
		return data, true // serve, mas não guarda
	}
	gzCache[file] = gzEntry{data: data, modTime: st.ModTime(), size: st.Size()}
	gzTotal += len(data)
	return data, true
}
