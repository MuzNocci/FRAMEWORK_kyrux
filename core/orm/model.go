package orm

import (
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Field descreve um campo do struct mapeado a uma coluna SQL.
type Field struct {
	Name         string
	Column       string
	IsPK         bool
	IsHash       bool // kyrux:"hash"    — auto-hash Argon2id na escrita
	IsEncrypt    bool // kyrux:"encrypt" — auto-cifra AES-256-GCM na escrita, decifra na leitura
	IsAutoNow    bool // kyrux:"autonow"     — CURRENT_TIMESTAMP automático em todo Update (ex: updated_at)
	IsAutoNowAdd bool // kyrux:"autonow_add" — CURRENT_TIMESTAMP só no INSERT, nunca tocado depois (ex: created_at)
	IsNanoID     bool // kyrux:"nanoid"  — string aleatória única gerada no INSERT quando o campo está vazio; tamanho vem de size:N (padrão 21)
	Unique       bool // kyrux:"unique"  — usado por migrations e pelo DDL automático do fallback SQLite
	FTS          bool // kyrux:"fts"     — busca full-text nativa (Query.Search); índice gerado por migrations
	IsImage      bool // kyrux:"image"   — admin exibe input de upload; arquivo vai para medias/<app>/<tabela>/
	IsVersion    bool // kyrux:"version" — trava otimista: Save só grava se a versão não mudou (ver Save)
	IsSoftDelete bool // kyrux:"softdelete" — Delete marca a data em vez de apagar; consultas ignoram as linhas marcadas
	GoIndex      int
	Size         int    // kyrux:"size:N" — usado por migrations
	Default      string // kyrux:"default:value" — valor padrão SQL se campo for vazio
	FK           string // kyrux:"fk:tabela" — REFERENCES tabela(id) na migration
	// FKLabel: coluna (ou colunas, separadas por "+") usada como rótulo no
	// <select> do admin — padrão: mostra o id. Cada parte é "coluna" (do
	// próprio model referenciado) ou "tabela.coluna" (segue o FK do model
	// referenciado até essa tabela — precisa haver um campo com
	// kyrux:"fk:tabela" nele). Ex: kyrux:"fklabel:clientes.nome+titulo"
	// no FK pra "projetos" mostra "<nome do cliente> — <título>".
	FKLabel string
}

// ModelMeta contém os metadados pré-computados de um model.
type ModelMeta struct {
	Table      string
	Fields     []Field
	PKField    *Field
	ColToField map[string]Field // índice coluna→Field pré-computado; evita rebuild por query
	Relations  map[string]Relation
	// SoftDelete é o campo kyrux:"softdelete" (ex: DeletedAt *time.Time), ou nil.
	SoftDelete *Field
}

// RelationKind diz como uma relação é resolvida.
type RelationKind int

const (
	RelBelongsTo  RelationKind = iota // *R, kyrux:"rel:<fk neste model>"
	RelHasMany                        // []R, kyrux:"rel:<fk em R>"
	RelManyToMany                     // []R, kyrux:"m2m:<pivô>[:<col deste>:<col de R>]"
	RelMorphMany                      // []R, kyrux:"morph:<nome>" → R tem <nome>_type e <nome>_id
)

// Relation é um campo de relação declarado com kyrux:"rel:<coluna>" — não é
// coluna; é preenchido por Query.With (carregamento antecipado, sem N+1):
//
//	type Post struct {
//	    ID          int64        `kyrux:"pk"`
//	    AutorID     int64        `kyrux:"fk:users"`
//	    Autor       *auth.User   `kyrux:"rel:autor_id"`   // pertence a (FK neste model)
//	    Comentarios []Comentario `kyrux:"rel:post_id"`    // tem muitos (FK no outro model)
//	}
//
//	posts, _ := orm.FromDB[Post](db).With("Autor", "Comentarios").All()
//
// Muitos-para-muitos usa uma tabela pivô; polimórfica guarda o tipo e o id
// do dono em R (ver RelManyToMany e RelMorphMany):
//
//	Tags        []Tag        `kyrux:"m2m:post_tags"`        // post_tags(post_id, tag_id)
//	Comentarios []Comentario `kyrux:"morph:commentable"`    // comentarios.commentable_type/_id
type Relation struct {
	Name    string       // nome do campo Go
	GoIndex int          // índice do campo
	Column  string       // coluna da FK (rel); em morph, a coluna <nome>_id
	Many    bool         // true: []R
	Elem    reflect.Type // tipo R (struct)
	Kind    RelationKind

	Pivot        string // m2m: tabela pivô
	PivotLocal   string // m2m: coluna da pivô que aponta para este model
	PivotForeign string // m2m: coluna da pivô que aponta para R
	MorphType    string // morph: coluna <nome>_type em R
}

var metaCache sync.Map // map[reflect.Type]*ModelMeta

// MetaOf retorna os metadados computados (cacheados) do model T — nomes de
// coluna, tags kyrux, chave primária. Usado por ferramentas que precisam
// introspectar models em runtime (ex: o admin).
func MetaOf[T any]() *ModelMeta { return metaOf[T]() }

// metaOf retorna o ModelMeta cacheado para o tipo T.
func metaOf[T any]() *ModelMeta {
	var zero T
	t := reflect.TypeOf(zero)
	if t == nil {
		panic("orm: T deve ser um struct concreto")
	}
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return cachedMeta(t)
}

// cachedMeta constrói e cacheia o ModelMeta para um reflect.Type.
// Usado tanto por metaOf (generics) quanto por Create (any).
func cachedMeta(t reflect.Type) *ModelMeta {
	if v, ok := metaCache.Load(t); ok {
		return v.(*ModelMeta)
	}
	meta := buildMeta(t)
	metaCache.Store(t, meta)
	return meta
}

func buildMeta(t reflect.Type) *ModelMeta {
	meta := &ModelMeta{Table: pluralSnake(t.Name())}
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		f := Field{
			Name:    sf.Name,
			Column:  toSnake(sf.Name),
			GoIndex: i,
		}
		if rel, ok := relationOf(t, sf, i); ok {
			if meta.Relations == nil {
				meta.Relations = map[string]Relation{}
			}
			meta.Relations[sf.Name] = rel
			continue
		}
		for _, part := range strings.Split(sf.Tag.Get("kyrux"), ",") {
			part = strings.TrimSpace(part)
			switch {
			case part == "pk":
				f.IsPK = true
			case part == "hash":
				f.IsHash = true
			case part == "encrypt":
				f.IsEncrypt = true
			case part == "autonow":
				f.IsAutoNow = true
			case part == "autonow_add":
				f.IsAutoNowAdd = true
			case part == "nanoid":
				f.IsNanoID = true
			case part == "unique":
				f.Unique = true
			case part == "fts":
				f.FTS = true
			case part == "image":
				f.IsImage = true
			case part == "version":
				f.IsVersion = true
			case part == "softdelete":
				f.IsSoftDelete = true
			case strings.HasPrefix(part, "column:"):
				f.Column = strings.TrimPrefix(part, "column:")
			case strings.HasPrefix(part, "size:"):
				f.Size, _ = strconv.Atoi(strings.TrimPrefix(part, "size:"))
			case strings.HasPrefix(part, "default:"):
				f.Default = strings.TrimPrefix(part, "default:")
			case strings.HasPrefix(part, "fk:"):
				f.FK = strings.TrimPrefix(part, "fk:")
			case strings.HasPrefix(part, "fklabel:"):
				f.FKLabel = strings.TrimPrefix(part, "fklabel:")
			}
		}
		// autonow/autonow_add implicam preenchimento no INSERT quando o
		// campo está zerado — a diferença entre os dois é só no Update
		// (ver Query.Update em query.go): autonow_add nunca é tocado de
		// novo depois do INSERT.
		if (f.IsAutoNow || f.IsAutoNowAdd) && f.Default == "" {
			f.Default = "CURRENT_TIMESTAMP"
		}

		// Metadata das tags kyrux entra direto na construção de SQL
		// estrutural (SELECT/INSERT/UPDATE, DDL do autoddl/migrations) sem
		// passar por placeholder — valida aqui, uma vez por tipo, em vez de
		// confiar que nenhuma tag futura virá de fonte não confiável.
		if !validIdent(f.Column) {
			panic(fmt.Sprintf("orm: model %s: coluna inválida no campo %s (tag kyrux %q ou nome do campo): %q", t.Name(), f.Name, sf.Tag.Get("kyrux"), f.Column))
		}
		if f.FK != "" && !validIdent(f.FK) {
			panic(fmt.Sprintf("orm: model %s: kyrux:\"fk:...\" inválido no campo %s: %q", t.Name(), f.Name, f.FK))
		}
		for _, part := range strings.Split(f.FKLabel, "+") {
			if part != "" && !validIdent(part) {
				panic(fmt.Sprintf("orm: model %s: kyrux:\"fklabel:...\" inválido no campo %s: %q", t.Name(), f.Name, f.FKLabel))
			}
		}
		// hash/encrypt só nos tipos que o ORM sabe proteger — em qualquer
		// outro, o valor iria para o banco em texto claro sem aviso.
		if (f.IsHash || f.IsEncrypt) && !protectableType(sf.Type) {
			panic(fmt.Sprintf("orm: model %s: kyrux:\"hash\"/\"encrypt\" no campo %s de tipo %s não é suportado (use string, *string, []byte ou sql.NullString)", t.Name(), f.Name, sf.Type))
		}
		if f.IsVersion {
			switch sf.Type.Kind() {
			case reflect.Int, reflect.Int32, reflect.Int64:
			default:
				panic(fmt.Sprintf("orm: model %s: kyrux:\"version\" no campo %s exige tipo inteiro", t.Name(), f.Name))
			}
		}
		if f.IsSoftDelete && !softDeleteType(sf.Type) {
			panic(fmt.Sprintf("orm: model %s: kyrux:\"softdelete\" no campo %s exige *time.Time ou sql.NullTime", t.Name(), f.Name))
		}
		if f.Default != "" && !validDefault(f.Default) {
			panic(fmt.Sprintf("orm: model %s: kyrux:\"default:...\" inválido no campo %s: %q", t.Name(), f.Name, f.Default))
		}

		meta.Fields = append(meta.Fields, f)
		if f.IsPK && meta.PKField == nil {
			cp := f
			meta.PKField = &cp
		}
		if f.IsSoftDelete && meta.SoftDelete == nil {
			cp := f
			meta.SoftDelete = &cp
		}
	}
	meta.ColToField = make(map[string]Field, len(meta.Fields))
	for _, f := range meta.Fields {
		meta.ColToField[f.Column] = f
	}
	return meta
}

var (
	nullStringType = reflect.TypeOf(sql.NullString{})
	nullTimeType   = reflect.TypeOf(sql.NullTime{})
	timeType       = reflect.TypeOf(time.Time{})
)

// softDeleteType reporta se o tipo aceita NULL e data — o que soft delete exige.
func softDeleteType(t reflect.Type) bool {
	return t == nullTimeType || (t.Kind() == reflect.Ptr && t.Elem() == timeType)
}

// protectableType reporta se o tipo é aceito por kyrux:"hash"/"encrypt".
func protectableType(t reflect.Type) bool {
	switch {
	case t.Kind() == reflect.String:
		return true
	case t.Kind() == reflect.Ptr && t.Elem().Kind() == reflect.String:
		return true
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return true
	case t == nullStringType:
		return true
	}
	return false
}

// relationOf lê kyrux:"rel:<coluna>", "m2m:<pivô>[:<local>:<estrangeira>]"
// ou "morph:<nome>" de um campo []R ou *R (R struct).
func relationOf(owner reflect.Type, sf reflect.StructField, idx int) (Relation, bool) {
	var kind, spec string
	for _, part := range strings.Split(sf.Tag.Get("kyrux"), ",") {
		part = strings.TrimSpace(part)
		for _, k := range []string{"rel:", "m2m:", "morph:"} {
			if v, ok := strings.CutPrefix(part, k); ok {
				kind, spec = k, v
			}
		}
	}
	if kind == "" {
		return Relation{}, false
	}
	bad := func(what string) {
		panic(fmt.Sprintf("orm: model %s: kyrux:\"%s...\" inválido no campo %s: %s", owner.Name(), kind, sf.Name, what))
	}
	rel := Relation{Name: sf.Name, GoIndex: idx}
	switch {
	case sf.Type.Kind() == reflect.Slice && sf.Type.Elem().Kind() == reflect.Struct:
		rel.Many, rel.Elem = true, sf.Type.Elem()
	case sf.Type.Kind() == reflect.Ptr && sf.Type.Elem().Kind() == reflect.Struct:
		rel.Elem = sf.Type.Elem()
	default:
		bad("o campo deve ser []Model ou *Model")
	}

	switch kind {
	case "rel:":
		if !validIdent(spec) {
			bad(fmt.Sprintf("%q", spec))
		}
		rel.Column = spec
		rel.Kind = RelBelongsTo
		if rel.Many {
			rel.Kind = RelHasMany
		}
	case "m2m:":
		if !rel.Many {
			bad("muitos-para-muitos exige um campo []Model")
		}
		parts := strings.Split(spec, ":")
		rel.Kind = RelManyToMany
		rel.Pivot = parts[0]
		rel.PivotLocal = toSnake(owner.Name()) + "_id"
		rel.PivotForeign = toSnake(rel.Elem.Name()) + "_id"
		switch len(parts) {
		case 1:
		case 3:
			rel.PivotLocal, rel.PivotForeign = parts[1], parts[2]
		default:
			bad("use m2m:<pivô> ou m2m:<pivô>:<coluna deste>:<coluna do outro>")
		}
		for _, id := range []string{rel.Pivot, rel.PivotLocal, rel.PivotForeign} {
			if !validIdent(id) {
				bad(fmt.Sprintf("%q", id))
			}
		}
	case "morph:":
		if !validIdent(spec) {
			bad(fmt.Sprintf("%q", spec))
		}
		rel.Kind = RelMorphMany
		rel.Column = spec + "_id"
		rel.MorphType = spec + "_type"
	}
	return rel, true
}

// toSnake converte CamelCase para snake_case com tratamento de acrônimos:
// ID → id, UserID → user_id, HTTPServer → http_server.
func toSnake(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 4)
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsUpper(r) {
			// Underscore antes de maiúscula que inicia palavra nova:
			// após minúscula, ou maiúscula seguida de minúscula (fim de acrônimo).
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

// pluralSnake converte um nome de tipo em nome de tabela snake_case plural.
//
//	User        → users
//	Category    → categories
//	Address     → addresses
//	UserProfile → user_profiles
func pluralSnake(typeName string) string {
	s := toSnake(typeName)
	switch {
	case strings.HasSuffix(s, "s") ||
		strings.HasSuffix(s, "x") ||
		strings.HasSuffix(s, "z") ||
		strings.HasSuffix(s, "sh") ||
		strings.HasSuffix(s, "ch"):
		return s + "es"
	case strings.HasSuffix(s, "y") && len(s) > 1 && !isVowel(rune(s[len(s)-2])):
		return s[:len(s)-1] + "ies"
	default:
		return s + "s"
	}
}

func isVowel(r rune) bool {
	return strings.ContainsRune("aeiou", r)
}
