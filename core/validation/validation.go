// Package validation valida dados de entrada com regras declarativas, no
// estilo do Laravel, com mensagens em português.
//
// Em structs, as regras vão na tag validate, separadas por "|"; parâmetros
// depois de ":" e separados por ",":
//
//	type Cadastro struct {
//	    Nome   string `form:"nome"  validate:"required|min:3|max:100" label:"Nome"`
//	    Email  string `form:"email" validate:"required|email|unique:users,email"`
//	    Senha  string `form:"senha" validate:"required|min:8|confirmed"`
//	    SenhaConfirmation string `form:"senha_confirmation"`
//	    Idade  *int   `form:"idade" validate:"nullable|integer|between:18,120"`
//	}
//
//	if errs := validation.Struct(&c); errs != nil {
//	    // errs["email"] = []string{"O campo E-mail já está em uso."}
//	}
//
// Para dados soltos (JSON genérico, query string), use Map:
//
//	errs := validation.Map(map[string]any{"q": q}, map[string]string{"q": "required|min:2"})
//
// O nome do campo nas mensagens vem da tag label; sem ela, do nome em form
// ou json; sem nenhuma, do nome do campo em snake_case.
package validation

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Errors guarda as mensagens de erro por campo. nil significa válido.
type Errors map[string][]string

// Error junta todas as mensagens (implementa error).
func (e Errors) Error() string {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, e[k]...)
	}
	return strings.Join(parts, " ")
}

// Has reporta se o campo tem erro.
func (e Errors) Has(field string) bool { return len(e[field]) > 0 }

// First devolve a primeira mensagem do campo, ou "".
func (e Errors) First(field string) string {
	if len(e[field]) == 0 {
		return ""
	}
	return e[field][0]
}

// Add acrescenta uma mensagem ao campo (útil para regras de negócio fora das tags).
func (e Errors) Add(field, msg string) { e[field] = append(e[field], msg) }

// Field é o que uma regra recebe para decidir.
type Field struct {
	Name   string         // chave do campo (form/json/snake_case)
	Label  string         // nome exibido nas mensagens
	Value  any            // valor (ponteiros já desreferenciados; nil se ausente)
	Params []string       // parâmetros da regra (depois do ":")
	Data   map[string]any // todos os campos, para regras que comparam (confirmed, same)
	// Numeric: o campo também tem numeric/integer — min/max/between comparam
	// o número, não o tamanho do texto.
	Numeric bool
}

// String devolve o valor como texto ("" para nil).
func (f Field) String() string {
	if f.Value == nil {
		return ""
	}
	if s, ok := f.Value.(string); ok {
		return s
	}
	return fmt.Sprint(f.Value)
}

// Rule decide se o campo é válido.
type Rule func(f Field) bool

var (
	mu       sync.RWMutex
	rules    = map[string]Rule{}
	messages = map[string]string{}
)

// Register cria (ou substitui) uma regra. message pode usar :field e
// :param0, :param1… (ou :params para todos, separados por vírgula).
//
//	validation.Register("cep", func(f validation.Field) bool {
//	    return regexp.MustCompile(`^\d{5}-?\d{3}$`).MatchString(f.String())
//	}, "O campo :field deve ser um CEP válido.")
func Register(name string, rule Rule, message string) {
	mu.Lock()
	defer mu.Unlock()
	rules[name] = rule
	if message != "" {
		messages[name] = message
	}
}

// Translator procura key ("validation.required",
// "validation.attributes.email") no idioma lang ("" = padrão).
type Translator func(lang, key string) (string, bool)

var translator Translator

// SetTranslator liga as mensagens às traduções (o bootstrap usa core/i18n):
// "validation.<regra>" substitui a mensagem embutida e
// "validation.attributes.<campo>" o rótulo, quando existirem.
func SetTranslator(t Translator) {
	mu.Lock()
	translator = t
	mu.Unlock()
}

func translate(lang, key string) (string, bool) {
	mu.RLock()
	t := translator
	mu.RUnlock()
	if t == nil {
		return "", false
	}
	return t(lang, key)
}

// SetMessage troca a mensagem de uma regra (ex: para outro idioma).
func SetMessage(rule, message string) {
	mu.Lock()
	messages[rule] = message
	mu.Unlock()
}

type parsedRule struct {
	name   string
	params []string
}

func parseRules(spec string) []parsedRule {
	var out []parsedRule
	for _, part := range strings.Split(spec, "|") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, param, has := strings.Cut(part, ":")
		r := parsedRule{name: name}
		if has {
			if name == "regex" || name == "not_regex" {
				r.params = []string{param} // a expressão pode ter vírgulas
			} else {
				r.params = strings.Split(param, ",")
			}
		}
		out = append(out, r)
	}
	return out
}

// check valida um campo contra spec e devolve as mensagens de erro.
func check(lang, name, label string, value any, spec string, data map[string]any) []string {
	if l, ok := translate(lang, "validation.attributes."+name); ok {
		label = l
	}
	rs := parseRules(spec)
	bail, numeric := false, false
	for _, r := range rs {
		switch r.name {
		case "bail":
			bail = true
		case "numeric", "integer":
			numeric = true
		}
	}
	empty := isEmpty(value)
	var errs []string
	for _, r := range rs {
		// nullable é só documentação: campo vazio já pula as regras comuns.
		if r.name == "nullable" || r.name == "bail" || r.name == "sometimes" {
			continue
		}
		// Campo vazio só passa por required*/accepted/confirmed — as demais
		// regras valem para o que foi preenchido (sem precisar de nullable).
		if empty && !implicitRule(r.name) {
			continue
		}
		mu.RLock()
		fn, ok := rules[r.name]
		msg := messages[r.name]
		mu.RUnlock()
		if !ok {
			panic(fmt.Sprintf("validation: regra desconhecida %q no campo %s", r.name, name))
		}
		f := Field{Name: name, Label: label, Value: value, Params: r.params, Data: data, Numeric: numeric}
		if !fn(f) {
			if m, ok := translate(lang, "validation."+r.name); ok {
				msg = m
			}
			errs = append(errs, format(msg, label, r.params, value))
			if bail || r.name == "required" {
				break
			}
		}
	}
	return errs
}

func implicitRule(name string) bool {
	switch name {
	case "required", "required_if", "required_unless", "required_with", "required_without", "accepted", "present":
		return true
	}
	return false
}

func format(msg, label string, params []string, value any) string {
	if msg == "" {
		msg = "O campo :field é inválido."
	}
	r := []string{":field", label, ":params", strings.Join(params, ", ")}
	for i := len(params) - 1; i >= 0; i-- { // :param10 antes de :param1
		r = append(r, fmt.Sprintf(":param%d", i), params[i])
	}
	return strings.NewReplacer(r...).Replace(msg)
}

// Map valida data com as regras de rules (campo → "regra|regra:param").
func Map(data map[string]any, rules map[string]string) Errors { return MapLang("", data, rules) }

// MapLang é Map com as mensagens no idioma lang (ver SetTranslator).
func MapLang(lang string, data map[string]any, rules map[string]string) Errors {
	var errs Errors
	keys := make([]string, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if msgs := check(lang, k, humanize(k), deref(data[k]), rules[k], data); len(msgs) > 0 {
			if errs == nil {
				errs = Errors{}
			}
			errs[k] = msgs
		}
	}
	return errs
}

// Struct valida v (struct ou ponteiro para struct) pelas tags validate.
func Struct(v any) Errors { return StructLang("", v) }

// StructLang é Struct com as mensagens no idioma lang (ver SetTranslator).
func StructLang(lang string, v any) Errors {
	rv := reflect.Indirect(reflect.ValueOf(v))
	if rv.Kind() != reflect.Struct {
		panic("validation: Struct exige um struct ou ponteiro para struct")
	}
	rt := rv.Type()
	data := map[string]any{}
	type item struct{ name, label, spec string }
	var items []item
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		name := FieldName(sf)
		data[name] = deref(rv.Field(i).Interface())
		data[sf.Name] = data[name] // permite referenciar pelo nome Go (same:Senha, unique:…,ID)
		if spec := sf.Tag.Get("validate"); spec != "" && spec != "-" {
			label := sf.Tag.Get("label")
			if label == "" {
				label = humanize(name)
			}
			items = append(items, item{name, label, spec})
		}
	}
	var errs Errors
	for _, it := range items {
		if msgs := check(lang, it.name, it.label, data[it.name], it.spec, data); len(msgs) > 0 {
			if errs == nil {
				errs = Errors{}
			}
			errs[it.name] = msgs
		}
	}
	return errs
}

// FieldName é a chave usada para um campo de struct: tag form, depois json,
// depois o nome em snake_case.
func FieldName(sf reflect.StructField) string {
	for _, tag := range []string{"form", "json"} {
		if n, _, _ := strings.Cut(sf.Tag.Get(tag), ","); n != "" && n != "-" {
			return n
		}
	}
	return snake(sf.Name)
}

func deref(v any) any {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil
	}
	return rv.Interface()
}

// isEmpty: nil, texto em branco, slice/map vazio. Números e bool nunca são
// "vazios" (0 e false são valores) — use ponteiro para distinguir ausente.
func isEmpty(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []byte:
		return len(x) == 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() == 0
	}
	return false
}

func humanize(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func snake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsUpper(r) {
			if i > 0 && (!unicode.IsUpper(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
