// Package i18n traduz textos da aplicação a partir de arquivos JSON.
//
// Arquivos: locales/<idioma>.json na raiz do projeto e
// apps/<app>/locales/<idioma>.json (os do app completam os da raiz). As
// chaves podem ser aninhadas — {"pedido": {"pago": "Pedido pago"}} vira
// "pedido.pago":
//
//	// locales/pt-BR.json
//	{"ola": "Olá, :nome!", "itens": "um item|:count itens"}
//	// locales/en.json
//	{"ola": "Hello, :nome!", "itens": "one item|:count items"}
//
// No Go:
//
//	i18n.T("en", "ola", "nome", "Ana")      // "Hello, Ana!"
//	i18n.Choice("pt-BR", "itens", 3)        // "3 itens"
//	i18n.TCtx(ctx, "ola", "nome", "Ana")    // idioma da requisição
//
// Nos templates (idioma da requisição):
//
//	{{ t "ola" "nome" .usuario.Nome }}   {{ tc "itens" .total }}   {{ locale }}
//
// O idioma da requisição vem do middleware Middleware: ?lang=, cookie
// kyrux_lang ou o cabeçalho Accept-Language, nessa ordem; sem nenhum, o
// padrão (APP_LOCALE). Chave sem tradução no idioma cai no idioma padrão e,
// sem nenhuma, devolve a própria chave.
package i18n

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	mu       sync.RWMutex
	catalogs = map[string]map[string]string{} // idioma → chave → texto
	def      = "pt-BR"
)

// SetDefault define o idioma padrão (APP_LOCALE).
func SetDefault(lang string) {
	mu.Lock()
	def = canonical(lang)
	mu.Unlock()
}

// Default devolve o idioma padrão.
func Default() string {
	mu.RLock()
	defer mu.RUnlock()
	return def
}

// Locales lista os idiomas carregados.
func Locales() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(catalogs))
	for l := range catalogs {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// Add acrescenta traduções ao idioma lang (chaves já planas).
func Add(lang string, entries map[string]string) {
	lang = canonical(lang)
	mu.Lock()
	defer mu.Unlock()
	c := catalogs[lang]
	if c == nil {
		c = map[string]string{}
		catalogs[lang] = c
	}
	for k, v := range entries {
		c[k] = v
	}
}

// Reset apaga todas as traduções (útil em testes).
func Reset() {
	mu.Lock()
	catalogs = map[string]map[string]string{}
	mu.Unlock()
}

// LoadDir carrega os <idioma>.json de dir. Pasta inexistente não é erro.
func LoadDir(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			return fmt.Errorf("i18n: %s: %w", f, err)
		}
		flat := map[string]string{}
		flatten("", raw, flat)
		Add(strings.TrimSuffix(filepath.Base(f), ".json"), flat)
	}
	return nil
}

// Load carrega locales/ da raiz e de cada app em appsDir.
func Load(root, appsDir string) error {
	if err := LoadDir(filepath.Join(root, "locales")); err != nil {
		return err
	}
	apps, _ := filepath.Glob(filepath.Join(appsDir, "*", "locales"))
	for _, d := range apps {
		if err := LoadDir(d); err != nil {
			return err
		}
	}
	return nil
}

func flatten(prefix string, in map[string]any, out map[string]string) {
	for k, v := range in {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		switch x := v.(type) {
		case map[string]any:
			flatten(key, x, out)
		case string:
			out[key] = x
		default:
			out[key] = fmt.Sprint(x)
		}
	}
}

// canonical normaliza "pt_br"/"PT-br" para "pt-BR".
func canonical(lang string) string {
	lang = strings.ReplaceAll(strings.TrimSpace(lang), "_", "-")
	base, region, has := strings.Cut(lang, "-")
	base = strings.ToLower(base)
	if !has {
		return base
	}
	return base + "-" + strings.ToUpper(region)
}

// lookup procura key em lang, depois na língua base (pt-BR → pt), depois no padrão.
func lookup(lang, key string) (string, bool) {
	mu.RLock()
	defer mu.RUnlock()
	for _, l := range []string{canonical(lang), strings.SplitN(canonical(lang), "-", 2)[0], def} {
		if s, ok := catalogs[l][key]; ok {
			return s, true
		}
	}
	return "", false
}

// Has reporta se a chave existe em lang (ou no idioma padrão).
func Has(lang, key string) bool {
	_, ok := lookup(lang, key)
	return ok
}

// T traduz key para lang, trocando :nome pelos pares (nome, valor) de args.
func T(lang, key string, args ...any) string {
	s, ok := lookup(lang, key)
	if !ok {
		s = key
	}
	return replace(s, args)
}

// Choice escolhe a forma pelo número n: "um item|:count itens" (1 | outros)
// ou "{0} nenhum|{1} um|[2,*] :count" (faixas explícitas). :count vira n.
func Choice(lang, key string, n int, args ...any) string {
	s, ok := lookup(lang, key)
	if !ok {
		s = key
	}
	return replace(pick(s, n), append([]any{"count", n}, args...))
}

func pick(s string, n int) string {
	forms := strings.Split(s, "|")
	for _, f := range forms {
		f = strings.TrimSpace(f)
		if strings.HasPrefix(f, "{") || strings.HasPrefix(f, "[") {
			end := strings.IndexAny(f, "}]")
			if end < 0 {
				continue
			}
			if inRange(f[1:end], n) {
				return strings.TrimSpace(f[end+1:])
			}
		}
	}
	plain := forms[:0:0]
	for _, f := range forms {
		if f = strings.TrimSpace(f); !strings.HasPrefix(f, "{") && !strings.HasPrefix(f, "[") {
			plain = append(plain, f)
		}
	}
	switch {
	case len(plain) == 0:
		return s
	case n == 1 || len(plain) == 1:
		return plain[0]
	default:
		return plain[1]
	}
}

func inRange(spec string, n int) bool {
	lo, hi, isRange := strings.Cut(spec, ",")
	if !isRange {
		v, err := strconv.Atoi(strings.TrimSpace(spec))
		return err == nil && v == n
	}
	l, e1 := strconv.Atoi(strings.TrimSpace(lo))
	if e1 != nil {
		return false
	}
	if h := strings.TrimSpace(hi); h == "*" {
		return n >= l
	} else if hv, err := strconv.Atoi(h); err == nil {
		return n >= l && n <= hv
	}
	return false
}

func replace(s string, args []any) string {
	if len(args) < 2 || !strings.Contains(s, ":") {
		return s
	}
	type pair struct{ k, v string }
	var ps []pair
	for i := 0; i+1 < len(args); i += 2 {
		ps = append(ps, pair{fmt.Sprint(args[i]), fmt.Sprint(args[i+1])})
	}
	// nomes maiores primeiro: :nome_completo antes de :nome
	sort.Slice(ps, func(i, j int) bool { return len(ps[i].k) > len(ps[j].k) })
	r := make([]string, 0, len(ps)*2)
	for _, p := range ps {
		r = append(r, ":"+p.k, p.v)
	}
	return strings.NewReplacer(r...).Replace(s)
}
