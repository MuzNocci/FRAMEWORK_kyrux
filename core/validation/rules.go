package validation

import (
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Regras embutidas. Todas, exceto required*/accepted/present, só rodam
// quando o campo foi preenchido.
func init() {
	builtin := []struct {
		name string
		fn   Rule
		msg  string
	}{
		{"required", func(f Field) bool { return !isEmpty(f.Value) }, "O campo :field é obrigatório."},
		{"present", func(f Field) bool { _, ok := f.Data[f.Name]; return ok }, "O campo :field deve estar presente."},
		{"required_if", requiredIf(true), "O campo :field é obrigatório quando :param0 é :param1."},
		{"required_unless", requiredIf(false), "O campo :field é obrigatório a menos que :param0 seja :param1."},
		{"required_with", requiredWith(true), "O campo :field é obrigatório quando :params está presente."},
		{"required_without", requiredWith(false), "O campo :field é obrigatório quando :params não está presente."},
		{"accepted", func(f Field) bool {
			switch strings.ToLower(f.String()) {
			case "1", "true", "on", "yes", "sim":
				return true
			}
			return false
		}, "O campo :field deve ser aceito."},

		{"string", func(f Field) bool { _, ok := f.Value.(string); return ok }, "O campo :field deve ser um texto."},
		{"numeric", func(f Field) bool { _, ok := toFloat(f.Value); return ok }, "O campo :field deve ser um número."},
		{"integer", func(f Field) bool {
			switch reflect.ValueOf(f.Value).Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				return true
			}
			_, err := strconv.ParseInt(strings.TrimSpace(f.String()), 10, 64)
			return err == nil
		}, "O campo :field deve ser um número inteiro."},
		{"boolean", func(f Field) bool {
			if _, ok := f.Value.(bool); ok {
				return true
			}
			switch strings.ToLower(f.String()) {
			case "1", "0", "true", "false", "on", "off":
				return true
			}
			return false
		}, "O campo :field deve ser verdadeiro ou falso."},

		{"min", sizeRule(func(n, p float64) bool { return n >= p }), "O campo :field deve ter no mínimo :param0."},
		{"max", sizeRule(func(n, p float64) bool { return n <= p }), "O campo :field deve ter no máximo :param0."},
		{"between", func(f Field) bool {
			if len(f.Params) != 2 {
				return false
			}
			n, ok := size(f)
			lo, e1 := strconv.ParseFloat(f.Params[0], 64)
			hi, e2 := strconv.ParseFloat(f.Params[1], 64)
			return ok && e1 == nil && e2 == nil && n >= lo && n <= hi
		}, "O campo :field deve estar entre :param0 e :param1."},
		{"size", sizeRule(func(n, p float64) bool { return n == p }), "O campo :field deve ter :param0."},
		{"digits", func(f Field) bool {
			s := f.String()
			n, err := strconv.Atoi(firstParam(f))
			return err == nil && len(s) == n && allDigits(s)
		}, "O campo :field deve ter :param0 dígitos."},

		{"email", func(f Field) bool {
			s := f.String()
			a, err := mail.ParseAddress(s)
			return err == nil && a.Address == s && strings.Contains(s[strings.LastIndex(s, "@"):], ".")
		}, "O campo :field deve ser um e-mail válido."},
		{"url", func(f Field) bool {
			u, err := url.Parse(f.String())
			return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
		}, "O campo :field deve ser uma URL válida."},
		{"uuid", func(f Field) bool { return reUUID.MatchString(f.String()) }, "O campo :field deve ser um UUID válido."},
		{"alpha", func(f Field) bool { return allRunes(f.String(), unicode.IsLetter) }, "O campo :field deve conter só letras."},
		{"alpha_num", func(f Field) bool {
			return allRunes(f.String(), func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
		}, "O campo :field deve conter só letras e números."},
		{"alpha_dash", func(f Field) bool {
			return allRunes(f.String(), func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' })
		}, "O campo :field deve conter só letras, números, - e _."},
		{"regex", func(f Field) bool { re := compile(firstParam(f)); return re != nil && re.MatchString(f.String()) }, "O formato do campo :field é inválido."},
		{"not_regex", func(f Field) bool { re := compile(firstParam(f)); return re != nil && !re.MatchString(f.String()) }, "O formato do campo :field é inválido."},
		{"starts_with", func(f Field) bool { return anyParam(f, strings.HasPrefix) }, "O campo :field deve começar com :params."},
		{"ends_with", func(f Field) bool { return anyParam(f, strings.HasSuffix) }, "O campo :field deve terminar com :params."},
		{"in", func(f Field) bool { return inParams(f) }, "O valor do campo :field não é permitido."},
		{"not_in", func(f Field) bool { return !inParams(f) }, "O valor do campo :field não é permitido."},

		{"confirmed", func(f Field) bool {
			return f.String() == stringOf(f.Data[f.Name+"_confirmation"])
		}, "A confirmação de :field não confere."},
		{"same", func(f Field) bool { return f.String() == stringOf(f.Data[firstParam(f)]) }, "Os campos :field e :param0 devem ser iguais."},
		{"different", func(f Field) bool { return f.String() != stringOf(f.Data[firstParam(f)]) }, "Os campos :field e :param0 devem ser diferentes."},

		{"date", func(f Field) bool { _, ok := toTime(f.Value); return ok }, "O campo :field deve ser uma data válida."},
		{"before", dateCmp(func(a, b time.Time) bool { return a.Before(b) }), "O campo :field deve ser uma data anterior a :param0."},
		{"after", dateCmp(func(a, b time.Time) bool { return a.After(b) }), "O campo :field deve ser uma data posterior a :param0."},

		{"cpf", func(f Field) bool { return validCPF(f.String()) }, "O campo :field deve ser um CPF válido."},
		{"cnpj", func(f Field) bool { return validCNPJ(f.String()) }, "O campo :field deve ser um CNPJ válido."},

		{"unique", uniqueRule, "O :field informado já está em uso."},
		{"exists", existsRule, "O :field selecionado é inválido."},
	}
	for _, b := range builtin {
		rules[b.name] = b.fn
		messages[b.name] = b.msg
	}
}

var reUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var reCache sync.Map

func compile(expr string) *regexp.Regexp {
	if v, ok := reCache.Load(expr); ok {
		return v.(*regexp.Regexp)
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil
	}
	reCache.Store(expr, re)
	return re
}

func firstParam(f Field) string {
	if len(f.Params) == 0 {
		return ""
	}
	return f.Params[0]
}

func stringOf(v any) string { return Field{Value: deref(v)}.String() }

func anyParam(f Field, fn func(s, p string) bool) bool {
	s := f.String()
	for _, p := range f.Params {
		if fn(s, p) {
			return true
		}
	}
	return false
}

func inParams(f Field) bool {
	s := f.String()
	for _, p := range f.Params {
		if s == p {
			return true
		}
	}
	return false
}

func allRunes(s string, ok func(rune) bool) bool {
	for _, r := range s {
		if !ok(r) {
			return false
		}
	}
	return s != ""
}

func allDigits(s string) bool { return allRunes(s, func(r rune) bool { return r >= '0' && r <= '9' }) }

func toFloat(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		return rv.Float(), true
	case reflect.String:
		n, err := strconv.ParseFloat(strings.TrimSpace(rv.String()), 64)
		return n, err == nil
	}
	return 0, false
}

// size: número (tipos numéricos, ou texto com numeric/integer), tamanho em
// caracteres (texto) ou quantidade de itens (slice/map).
func size(f Field) (float64, bool) {
	rv := reflect.ValueOf(f.Value)
	switch rv.Kind() {
	case reflect.String:
		if f.Numeric {
			return toFloat(f.Value)
		}
		return float64(utf8.RuneCountInString(rv.String())), true
	case reflect.Slice, reflect.Map, reflect.Array:
		return float64(rv.Len()), true
	}
	return toFloat(f.Value)
}

func sizeRule(cmp func(n, p float64) bool) Rule {
	return func(f Field) bool {
		p, err := strconv.ParseFloat(firstParam(f), 64)
		n, ok := size(f)
		return err == nil && ok && cmp(n, p)
	}
}

func requiredIf(equal bool) Rule {
	return func(f Field) bool {
		if len(f.Params) < 2 {
			return true
		}
		other := stringOf(f.Data[f.Params[0]])
		match := false
		for _, v := range f.Params[1:] {
			if other == v {
				match = true
			}
		}
		if match != equal {
			return true
		}
		return !isEmpty(f.Value)
	}
}

// requiredWith: com with=true, obrigatório se algum dos campos citados foi
// preenchido; com with=false, obrigatório se algum deles está vazio.
func requiredWith(with bool) Rule {
	return func(f Field) bool {
		need := false
		for _, p := range f.Params {
			if present := !isEmpty(deref(f.Data[p])); present == with {
				need = true
			}
		}
		return !need || !isEmpty(f.Value)
	}
}

var dateLayouts = []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02", "02/01/2006"}

func toTime(v any) (time.Time, bool) {
	if t, ok := v.(time.Time); ok {
		return t, !t.IsZero()
	}
	s := strings.TrimSpace(Field{Value: v}.String())
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// dateCmp: o parâmetro é uma data, "today"/"hoje", "now"/"agora" ou o nome
// de outro campo.
func dateCmp(cmp func(a, b time.Time) bool) Rule {
	return func(f Field) bool {
		a, ok := toTime(f.Value)
		if !ok {
			return false
		}
		p := firstParam(f)
		var b time.Time
		switch strings.ToLower(p) {
		case "today", "hoje":
			n := time.Now()
			b = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location())
		case "now", "agora":
			b = time.Now()
		default:
			if other, ok := f.Data[p]; ok {
				if b, ok = toTime(deref(other)); !ok {
					return false
				}
			} else if b, ok = toTime(p); !ok {
				return false
			}
		}
		return cmp(a, b)
	}
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func validCPF(s string) bool {
	d := onlyDigits(s)
	if len(d) != 11 || strings.Count(d, d[:1]) == 11 {
		return false
	}
	for _, n := range []int{9, 10} {
		sum := 0
		for i := 0; i < n; i++ {
			sum += int(d[i]-'0') * (n + 1 - i)
		}
		dv := sum * 10 % 11 % 10
		if dv != int(d[n]-'0') {
			return false
		}
	}
	return true
}

func validCNPJ(s string) bool {
	d := onlyDigits(s)
	if len(d) != 14 || strings.Count(d, d[:1]) == 14 {
		return false
	}
	weights := [][]int{{5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}, {6, 5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}}
	for k, w := range weights {
		sum := 0
		for i, x := range w {
			sum += int(d[i]-'0') * x
		}
		dv := sum % 11
		if dv < 2 {
			dv = 0
		} else {
			dv = 11 - dv
		}
		if dv != int(d[12+k]-'0') {
			return false
		}
	}
	return true
}
