package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"kyrux/core/validation"
)

// MaxMultipartMemory é quanto de um upload multipart fica em memória; o
// resto vai para arquivos temporários. O tamanho total do corpo é limitado
// pelo middleware MaxBodySize (32 MB por padrão).
var MaxMultipartMemory int64 = 8 << 20

// ErrNoFile é devolvido por File quando o campo não veio no formulário.
var ErrNoFile = http.ErrMissingFile

type inputState struct {
	formErr  error
	parsed   bool
	jsonDone bool
	body     []byte
	jsonMap  map[string]any
	jsonErr  error
}

func (c *Context) input() *inputState {
	if c.in == nil {
		c.in = &inputState{}
	}
	return c.in
}

func (c *Context) isJSON() bool {
	mt, _, _ := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// parseForm lê o corpo de formulário (urlencoded ou multipart) uma vez.
func (c *Context) parseForm() error {
	in := c.input()
	if in.parsed {
		return in.formErr
	}
	in.parsed = true
	if c.isJSON() {
		in.formErr = c.Request.ParseForm() // só a query string
		return in.formErr
	}
	mt, _, _ := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
	if mt == "multipart/form-data" {
		in.formErr = c.Request.ParseMultipartForm(MaxMultipartMemory)
	} else {
		in.formErr = c.Request.ParseForm()
	}
	return in.formErr
}

// Body devolve o corpo bruto da requisição (lido uma vez e guardado).
func (c *Context) Body() ([]byte, error) {
	in := c.input()
	if in.body != nil {
		return in.body, nil
	}
	if c.Request.Body == nil {
		in.body = []byte{}
		return in.body, nil
	}
	b, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, err
	}
	in.body = b
	c.Request.Body = io.NopCloser(bytes.NewReader(b))
	return b, nil
}

func (c *Context) jsonBody() map[string]any {
	in := c.input()
	if in.jsonDone {
		return in.jsonMap
	}
	in.jsonDone = true
	if !c.isJSON() {
		return nil
	}
	b, err := c.Body()
	if err != nil || len(b) == 0 {
		in.jsonErr = err
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		in.jsonErr = err
		return nil
	}
	in.jsonMap = m
	return m
}

// Form devolve o valor do campo do formulário enviado no corpo (POST/PUT/
// PATCH, urlencoded ou multipart). Campo ausente: "".
func (c *Context) Form(key string) string {
	if c.parseForm() != nil || c.Request.PostForm == nil {
		return ""
	}
	return c.Request.PostForm.Get(key)
}

// FormDefault é Form com valor padrão para campo ausente ou vazio.
func (c *Context) FormDefault(key, def string) string {
	if v := c.Form(key); v != "" {
		return v
	}
	return def
}

// FormAll devolve todos os valores do campo (checkboxes, <select multiple>).
func (c *Context) FormAll(key string) []string {
	if c.parseForm() != nil || c.Request.PostForm == nil {
		return nil
	}
	return c.Request.PostForm[key]
}

// Input procura key no corpo JSON, depois no formulário, depois na query
// string — o mesmo código atende formulário HTML e API.
func (c *Context) Input(key string) string {
	if m := c.jsonBody(); m != nil {
		if v, ok := m[key]; ok && v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			return fmt.Sprint(v)
		}
	}
	if v := c.Form(key); v != "" {
		return v
	}
	return c.Query(key)
}

// Has reporta se key veio no corpo (JSON ou formulário) ou na query string.
func (c *Context) Has(key string) bool {
	if m := c.jsonBody(); m != nil {
		if _, ok := m[key]; ok {
			return true
		}
	}
	if c.parseForm() == nil && c.Request.PostForm != nil {
		if _, ok := c.Request.PostForm[key]; ok {
			return true
		}
	}
	_, ok := c.queryVals()[key]
	return ok
}

// File devolve o arquivo enviado no campo key de um formulário multipart.
func (c *Context) File(key string) (*multipart.FileHeader, error) {
	if err := c.parseForm(); err != nil {
		return nil, err
	}
	if c.Request.MultipartForm == nil || len(c.Request.MultipartForm.File[key]) == 0 {
		return nil, ErrNoFile
	}
	return c.Request.MultipartForm.File[key][0], nil
}

// Files devolve todos os arquivos do campo key (<input type="file" multiple>).
func (c *Context) Files(key string) []*multipart.FileHeader {
	if c.parseForm() != nil || c.Request.MultipartForm == nil {
		return nil
	}
	return c.Request.MultipartForm.File[key]
}

// SaveFile grava o upload em dst (cria as pastas). dst é decidido pelo seu
// código — nunca use fh.Filename direto no caminho; veja SafeFilename.
func (c *Context) SaveFile(fh *multipart.FileHeader, dst string) error {
	src, err := fh.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// SafeFilename reduz o nome enviado pelo cliente a [A-Za-z0-9._-], sem
// pastas — o nome original nunca é confiável (../../etc/passwd).
func SafeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		}
	}
	s := strings.TrimLeft(b.String(), ".")
	if s == "" {
		s = "arquivo"
	}
	return s
}

// ErrBind é devolvido (embrulhado) por Bind quando o corpo não pôde ser lido.
var ErrBind = errors.New("router: corpo da requisição inválido")

// Bind preenche dst (ponteiro para struct) com o corpo: JSON quando o
// Content-Type é JSON; senão o formulário (e a query string). Os nomes vêm
// das tags form e json, ou do nome do campo em snake_case — os mesmos que a
// validação usa.
//
//	var f CadastroForm
//	if err := ctx.Bind(&f); err != nil { ... }
func (c *Context) Bind(dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Ptr || rv.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("router: Bind exige ponteiro para struct")
	}
	if c.isJSON() {
		b, err := c.Body()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBind, err)
		}
		if len(bytes.TrimSpace(b)) == 0 {
			return nil
		}
		if err := json.Unmarshal(b, dst); err != nil {
			return fmt.Errorf("%w: %v", ErrBind, err)
		}
		return nil
	}
	if err := c.parseForm(); err != nil {
		return fmt.Errorf("%w: %v", ErrBind, err)
	}
	return bindForm(rv.Elem(), c.Request)
}

// Validate faz Bind em dst e valida pelas tags validate. Corpo ilegível
// vira erro no campo "_body". nil significa tudo certo.
//
//	var f CadastroForm
//	if errs := ctx.Validate(&f); errs != nil {
//	    render.For("contas").Render(ctx, "cadastro.html", map[string]any{"errors": errs, "form": f})
//	    return
//	}
func (c *Context) Validate(dst any) validation.Errors {
	err := c.Bind(dst)
	var fe *FieldErrors
	if err != nil && !errors.As(err, &fe) {
		return validation.Errors{"_body": {"Não foi possível ler os dados enviados."}}
	}
	lang, _ := c.Get("i18n.locale") // posto pelo middleware de core/i18n
	ls, _ := lang.(string)
	errs := validation.StructLang(ls, dst)
	if fe != nil {
		if errs == nil {
			errs = validation.Errors{}
		}
		for field, msg := range fe.Fields {
			errs[field] = []string{msg}
		}
	}
	return errs
}

// FieldErrors lista os campos do formulário que não puderam ser convertidos
// para o tipo do struct (ex: "abc" num int). Bind preenche os demais campos.
type FieldErrors struct {
	Fields map[string]string // campo → mensagem
}

func (e *FieldErrors) Error() string {
	var parts []string
	for f, m := range e.Fields {
		parts = append(parts, f+": "+m)
	}
	return ErrBind.Error() + ": " + strings.Join(parts, "; ")
}

func (e *FieldErrors) Unwrap() error { return ErrBind }

var (
	fileHeaderPtr = reflect.TypeOf((*multipart.FileHeader)(nil))
	timeType      = reflect.TypeOf(time.Time{})
)

var formTimeLayouts = []string{"2006-01-02", "2006-01-02T15:04", "2006-01-02T15:04:05", time.RFC3339, "02/01/2006"}

func bindForm(v reflect.Value, r *http.Request) error {
	var fe *FieldErrors
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() || sf.Tag.Get("form") == "-" {
			continue
		}
		name := validation.FieldName(sf)
		fv := v.Field(i)
		if sf.Type == fileHeaderPtr {
			if r.MultipartForm != nil && len(r.MultipartForm.File[name]) > 0 {
				fv.Set(reflect.ValueOf(r.MultipartForm.File[name][0]))
			}
			continue
		}
		vals, ok := r.Form[name]
		if !ok {
			continue
		}
		if err := setField(fv, vals); err != nil {
			if fe == nil {
				fe = &FieldErrors{Fields: map[string]string{}}
			}
			label := sf.Tag.Get("label")
			if label == "" {
				label = name
			}
			fe.Fields[name] = "O campo " + label + " tem um valor inválido (" + err.Error() + ")."
		}
	}
	if fe != nil {
		return fe
	}
	return nil
}

func setField(fv reflect.Value, vals []string) error {
	if fv.Kind() == reflect.Slice && fv.Type().Elem().Kind() != reflect.Uint8 {
		out := reflect.MakeSlice(fv.Type(), 0, len(vals))
		for _, s := range vals {
			el := reflect.New(fv.Type().Elem()).Elem()
			if err := setScalar(el, s); err != nil {
				return err
			}
			out = reflect.Append(out, el)
		}
		fv.Set(out)
		return nil
	}
	s := ""
	if len(vals) > 0 {
		s = vals[len(vals)-1]
	}
	if fv.Kind() == reflect.Ptr {
		if strings.TrimSpace(s) == "" {
			fv.Set(reflect.Zero(fv.Type())) // vazio → nil (campo opcional)
			return nil
		}
		p := reflect.New(fv.Type().Elem())
		if err := setScalar(p.Elem(), s); err != nil {
			return err
		}
		fv.Set(p)
		return nil
	}
	return setScalar(fv, s)
}

func setScalar(fv reflect.Value, s string) error {
	s = strings.TrimSpace(s)
	if fv.Type() == timeType {
		if s == "" {
			fv.Set(reflect.Zero(timeType))
			return nil
		}
		for _, l := range formTimeLayouts {
			if t, err := time.Parse(l, s); err == nil {
				fv.Set(reflect.ValueOf(t))
				return nil
			}
		}
		return fmt.Errorf("data inválida %q", s)
	}
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
	case reflect.Bool:
		switch strings.ToLower(s) {
		case "1", "true", "on", "yes", "sim":
			fv.SetBool(true)
		default:
			fv.SetBool(false)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if s == "" {
			fv.SetInt(0)
			return nil
		}
		n, err := strconv.ParseInt(s, 10, fv.Type().Bits())
		if err != nil {
			return fmt.Errorf("número inteiro inválido %q", s)
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if s == "" {
			fv.SetUint(0)
			return nil
		}
		n, err := strconv.ParseUint(s, 10, fv.Type().Bits())
		if err != nil {
			return fmt.Errorf("número inválido %q", s)
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		if s == "" {
			fv.SetFloat(0)
			return nil
		}
		n, err := strconv.ParseFloat(strings.Replace(s, ",", ".", 1), fv.Type().Bits())
		if err != nil {
			return fmt.Errorf("número inválido %q", s)
		}
		fv.SetFloat(n)
	}
	return nil
}
