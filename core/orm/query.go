package orm

import (
	"context"
	"database/sql"
	"fmt"
	"kyrux/core/database"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// reIdent valida nomes de coluna e expressões ORDER BY contra SQL injection.
// Aceita: coluna, tabela.coluna, coluna ASC, coluna DESC.
var reIdent = regexp.MustCompile(`(?i)^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)?(\s+(ASC|DESC))?$`)

func validIdent(s string) bool { return reIdent.MatchString(strings.TrimSpace(s)) }

// reJoinOn valida a cláusula ON de um JOIN: "tabela.coluna = tabela.coluna".
var reJoinOn = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\.[a-zA-Z_][a-zA-Z0-9_]*\s*=\s*[a-zA-Z_][a-zA-Z0-9_]*\.[a-zA-Z_][a-zA-Z0-9_]*$`)

func validJoinOn(s string) bool { return reJoinOn.MatchString(strings.TrimSpace(s)) }

// reDefault valida o valor de kyrux:"default:..." — entra sem placeholder
// direto no DDL (autoddl/migrations) e no INSERT (rowValues), então precisa
// ser restrito a formas que não podem carregar SQL adicional: número,
// string entre aspas simples (sem aspas escapadas), identificador/palavra-
// chave opcionalmente seguido de "()" (CURRENT_TIMESTAMP, NOW(), TRUE...).
var reDefault = regexp.MustCompile(`(?i)^(-?[0-9]+(\.[0-9]+)?|'[^']*'|[a-zA-Z_][a-zA-Z0-9_]*(\(\))?)$`)

func validDefault(s string) bool { return reDefault.MatchString(strings.TrimSpace(s)) }

// whereClause é uma condição do WHERE com o conectivo que a liga à anterior.
type whereClause struct {
	cond string
	or   bool
}

// Query é um builder fluente de consultas SQL para o tipo T.
// Construa com orm.From[T](connName), orm.FromDB[T](db) ou orm.FromTx[T](tx)
// e encadeie os métodos antes de executar.
type Query[T any] struct {
	ctx      context.Context
	exec     sqlExec
	primary  bool     // Primary(): leituras no banco primário, não na réplica
	with     []string // relações a carregar (With)
	driver   string
	schema   string
	meta     *ModelMeta
	cols     []string
	joins    []string
	where    []whereClause
	args     []any
	orderBy  []string
	rankArgs []any // argumentos extras da expressão de ranking no ORDER BY — ver Search
	distinct bool
	limit    int
	offset   int
	trashed  trashedMode // soft delete: sem apagados (padrão), com ou só apagados
	err      error
}

type trashedMode int8

const (
	withoutTrashed trashedMode = iota
	withTrashed
	onlyTrashed
)

// Ctx define o context das queries deste builder — cancelamento quando o
// cliente desconecta, prazo e tracing:
//
//	posts, err := orm.FromDB[Post](db).Ctx(ctx.Request.Context()).All()
//
// Sem Ctx, vale o context da transação (TransactionContext) ou Background,
// sempre com o prazo padrão de DB_QUERY_TIMEOUT quando ctx não tiver prazo.
func (q *Query[T]) Ctx(ctx context.Context) *Query[T] {
	q.ctx = ctx
	return q
}

// Primary força as leituras deste builder no banco primário, mesmo com
// réplica de leitura (DB_READ_DSN) configurada — use quando precisar ler o
// que acabou de escrever (a réplica pode estar alguns instantes atrás).
func (q *Query[T]) Primary() *Query[T] {
	q.primary = true
	return q
}

// readExec é onde as leituras rodam: a réplica de leitura, se houver (e o
// builder não estiver numa transação nem em Primary), ou o próprio exec.
func (q *Query[T]) readExec() sqlExec {
	if q.primary {
		return q.exec
	}
	if db, ok := q.exec.(*database.DB); ok && db.Read != nil {
		return db.Read
	}
	return q.exec
}

// With carrega as relações declaradas com kyrux:"rel:<coluna>" junto com o
// resultado — uma query a mais por relação, qualquer que seja o número de
// linhas (sem N+1). Vale para All, First, Last, Paginate, PaginateNoCount,
// PaginateAfter e Chunk:
//
//	posts, err := orm.FromDB[Post](db).With("Autor", "Comentarios").All()
func (q *Query[T]) With(relations ...string) *Query[T] {
	for _, name := range relations {
		if _, ok := q.meta.Relations[name]; !ok {
			q.err = fmt.Errorf("orm: with: %s não tem relação %q (declare o campo com kyrux:\"rel:<coluna>\")", q.meta.Table, name)
			return q
		}
	}
	q.with = append(q.with, relations...)
	return q
}

// Select define as colunas a retornar (ex: "id", "first_name", "email").
// Sem chamada a Select, usa SELECT *.
// Atenção: colunas não selecionadas ficam com zero value no struct resultante.
func (q *Query[T]) Select(cols ...string) *Query[T] {
	for _, c := range cols {
		if !validIdent(c) {
			q.err = fmt.Errorf("orm: select: identificador inválido: %q", c)
			return q
		}
	}
	q.cols = cols
	return q
}

// Distinct adiciona DISTINCT ao SELECT.
func (q *Query[T]) Distinct() *Query[T] {
	q.distinct = true
	return q
}

// addJoin valida e registra uma cláusula de JOIN.
func (q *Query[T]) addJoin(kind, table, on string) *Query[T] {
	if !validIdent(table) {
		q.err = fmt.Errorf("orm: join: tabela inválida: %q", table)
		return q
	}
	if !validJoinOn(on) {
		q.err = fmt.Errorf("orm: join: cláusula ON inválida (esperado \"tabela.col = tabela.col\"): %q", on)
		return q
	}
	q.joins = append(q.joins, kind+" JOIN "+table+" ON "+on)
	return q
}

// Join adiciona um INNER JOIN — use para FILTRAR pela tabela relacionada
// (equivalente a atravessar relações no filter do Django). Com JOIN, o
// SELECT usa "tabela_base.*", então o resultado continua sendo []T sem
// conflito de colunas; qualifique as colunas do Where com o nome da tabela:
//
//	posts, _ := orm.From[Post](db).
//	    Join("users", "users.id = posts.user_id").
//	    Where("users.is_active = ?", true).
//	    All()
//
// Para CARREGAR os registros relacionados, use orm.Prefetch.
func (q *Query[T]) Join(table, on string) *Query[T] { return q.addJoin("INNER", table, on) }

// LeftJoin adiciona um LEFT JOIN — mesmas regras de Join.
func (q *Query[T]) LeftJoin(table, on string) *Query[T] { return q.addJoin("LEFT", table, on) }

// Where adiciona uma condição AND em SQL livre à cláusula WHERE.
// Use ? como placeholder; para PostgreSQL são reescritos para $N automaticamente.
//
//	q.Where("active = ?", true).Where("age > ?", 18)
//
// Where é SQL livre: a proteção contra SQL injection depende inteiramente
// de nunca concatenar entrada do usuário em cond, só passá-la em args. Para
// filtros comuns, prefira os métodos tipados (WhereEq, WhereIn, WhereLike,
// WhereGt/WhereGte/WhereLt/WhereLte, WhereNull/WhereNotNull), que validam o
// nome da coluna e não têm essa armadilha. É idêntico a WhereSQL — mantido
// por compatibilidade; WhereSQL é o nome recomendado, pois deixa explícito
// na leitura do código que ali está SQL livre.
func (q *Query[T]) Where(cond string, args ...any) *Query[T] {
	q.where = append(q.where, whereClause{cond: cond})
	q.args = append(q.args, args...)
	return q
}

// OrWhere adiciona uma condição OR em SQL livre à cláusula WHERE. Cada
// condição é parentesizada individualmente; a precedência entre AND e OR
// segue o SQL (AND liga mais forte). Mesma ressalva de Where quanto a SQL
// injection — é idêntico a OrWhereSQL.
//
//	q.Where("tipo = ?", "a").OrWhere("tipo = ?", "b") // (tipo = ?) OR (tipo = ?)
func (q *Query[T]) OrWhere(cond string, args ...any) *Query[T] {
	q.where = append(q.where, whereClause{cond: cond, or: true})
	q.args = append(q.args, args...)
	return q
}

// WhereSQL é sinônimo de Where: uma condição AND em SQL livre. Use quando
// nenhum método tipado cobre o filtro — o nome deixa explícito, na leitura
// do código, que ali está SQL livre e não um filtro validado.
//
//	q.WhereSQL("LOWER(name) = LOWER(?)", name)
func (q *Query[T]) WhereSQL(cond string, args ...any) *Query[T] { return q.Where(cond, args...) }

// OrWhereSQL é sinônimo de OrWhere — ver WhereSQL.
func (q *Query[T]) OrWhereSQL(cond string, args ...any) *Query[T] { return q.OrWhere(cond, args...) }

// whereOp adiciona "col <op> ?" à cláusula WHERE, validando col como
// identificador — base compartilhada pelos métodos tipados (WhereEq,
// WhereLike, WhereGt, ...) que não precisam de SQL livre.
func (q *Query[T]) whereOp(col, op string, val any, or bool) *Query[T] {
	if !validIdent(col) {
		q.err = fmt.Errorf("orm: where: identificador inválido: %q", col)
		return q
	}
	q.where = append(q.where, whereClause{cond: col + " " + op + " ?", or: or})
	q.args = append(q.args, val)
	return q
}

// WhereEq adiciona "col = ?" — forma tipada e segura de Where("col = ?", val).
func (q *Query[T]) WhereEq(col string, val any) *Query[T] { return q.whereOp(col, "=", val, false) }

// OrWhereEq é a variante OR de WhereEq.
func (q *Query[T]) OrWhereEq(col string, val any) *Query[T] { return q.whereOp(col, "=", val, true) }

// WhereNe adiciona "col <> ?".
func (q *Query[T]) WhereNe(col string, val any) *Query[T] { return q.whereOp(col, "<>", val, false) }

// WhereGt adiciona "col > ?".
func (q *Query[T]) WhereGt(col string, val any) *Query[T] { return q.whereOp(col, ">", val, false) }

// WhereGte adiciona "col >= ?".
func (q *Query[T]) WhereGte(col string, val any) *Query[T] { return q.whereOp(col, ">=", val, false) }

// WhereLt adiciona "col < ?".
func (q *Query[T]) WhereLt(col string, val any) *Query[T] { return q.whereOp(col, "<", val, false) }

// WhereLte adiciona "col <= ?".
func (q *Query[T]) WhereLte(col string, val any) *Query[T] { return q.whereOp(col, "<=", val, false) }

// WhereLike adiciona "col LIKE ?" — lembre de incluir os "%" no pattern
// (o método não os adiciona sozinho, para não impor um comportamento
// específico de prefixo/sufixo/contém).
//
//	q.WhereLike("name", "%"+termo+"%")
func (q *Query[T]) WhereLike(col, pattern string) *Query[T] {
	return q.whereOp(col, "LIKE", pattern, false)
}

// OrWhereLike é a variante OR de WhereLike.
func (q *Query[T]) OrWhereLike(col, pattern string) *Query[T] {
	return q.whereOp(col, "LIKE", pattern, true)
}

// WhereNull adiciona "col IS NULL".
func (q *Query[T]) WhereNull(col string) *Query[T] {
	if !validIdent(col) {
		q.err = fmt.Errorf("orm: wherenull: identificador inválido: %q", col)
		return q
	}
	q.where = append(q.where, whereClause{cond: col + " IS NULL"})
	return q
}

// WhereNotNull adiciona "col IS NOT NULL".
func (q *Query[T]) WhereNotNull(col string) *Query[T] {
	if !validIdent(col) {
		q.err = fmt.Errorf("orm: wherenotnull: identificador inválido: %q", col)
		return q
	}
	q.where = append(q.where, whereClause{cond: col + " IS NOT NULL"})
	return q
}

// Asc formata col para ordenação ascendente — sintaxe alternativa a
// "coluna ASC" para montar OrderBy programaticamente:
//
//	q.OrderBy(orm.Desc("created_at"), orm.Asc("id"))
func Asc(col string) string { return col + " ASC" }

// Desc formata col para ordenação descendente — ver Asc.
func Desc(col string) string { return col + " DESC" }

// maxWhereInSize limita quantos valores WhereIn aceita numa única chamada —
// uma lista gigante gera uma query com milhares de placeholders, o que
// esbarra em limites de driver (PostgreSQL: 65535 no total) e degrada
// performance bem antes disso. Listas maiores devem ser paginadas ou
// reescritas como subquery/JOIN.
const maxWhereInSize = 5000

// WhereIn adiciona "col IN (...)" com expansão automática de placeholders.
// Aceita valores variádicos ou um único slice:
//
//	q.WhereIn("id", 1, 2, 3)
//	q.WhereIn("id", ids) // ids pode ser []int64, []string, etc.
//
// Lista vazia corresponde a nenhum resultado (comportamento do Django __in=[]).
// Lista com mais de maxWhereInSize valores gera erro — ver a constante.
func (q *Query[T]) WhereIn(col string, vals ...any) *Query[T] {
	if !validIdent(col) {
		q.err = fmt.Errorf("orm: wherein: identificador inválido: %q", col)
		return q
	}
	if len(vals) == 1 {
		if rv := reflect.ValueOf(vals[0]); rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			expanded := make([]any, rv.Len())
			for i := range expanded {
				expanded[i] = rv.Index(i).Interface()
			}
			vals = expanded
		}
	}
	if len(vals) == 0 {
		q.where = append(q.where, whereClause{cond: "1 = 0"})
		return q
	}
	if len(vals) > maxWhereInSize {
		q.err = fmt.Errorf("orm: wherein: lista com %d valores excede o limite de %d — pagine ou reescreva como subquery/JOIN", len(vals), maxWhereInSize)
		return q
	}
	// O tamanho da lista é arredondado para cima (repetindo o último valor,
	// o que não muda o resultado do IN): listas de 7, 8 ou 9 itens geram o
	// mesmo SQL, então o cache de prepared statements guarda poucas variantes
	// em vez de uma por tamanho.
	vals = padInList(vals)
	// Oracle recusa mais de 1000 itens num IN: quebra em vários, ligados por OR.
	per := dialectOf(q.driver).maxInList()
	var sb strings.Builder
	if len(vals) > per {
		sb.WriteByte('(')
	}
	for start := 0; start < len(vals); start += per {
		end := min(start+per, len(vals))
		if start > 0 {
			sb.WriteString(" OR ")
		}
		sb.WriteString(col)
		sb.WriteString(" IN (")
		for i := start; i < end; i++ {
			if i > start {
				sb.WriteString(", ")
			}
			sb.WriteByte('?')
		}
		sb.WriteByte(')')
	}
	if len(vals) > per {
		sb.WriteByte(')')
	}
	q.where = append(q.where, whereClause{cond: sb.String()})
	q.args = append(q.args, vals...)
	return q
}

// padInList arredonda o tamanho da lista para o próximo degrau (1, 2, 4, 8,
// 16, 32, 64, 128, 256, depois múltiplos de 256), repetindo o último valor.
func padInList(vals []any) []any {
	n := len(vals)
	target := 1
	for target < n && target < 256 {
		target <<= 1
	}
	if n > 256 {
		target = (n + 255) / 256 * 256
	}
	target = min(target, maxWhereInSize)
	if target <= n {
		return vals
	}
	out := make([]any, target)
	copy(out, vals)
	for i := n; i < target; i++ {
		out[i] = vals[n-1]
	}
	return out
}

// Search filtra por uma condição de busca full-text (linguagem natural)
// sobre uma coluna marcada com kyrux:"fts" no model, e por padrão ordena o
// resultado por relevância (mais relevante primeiro). Para desempatar por
// outro critério, encadeie OrderBy depois — ele só ACRESCENTA colunas ao
// final, a relevância continua sendo o critério primário:
//
//	orm.FromDB[Post](db).Search("conteudo", "kyrux orm").All()               // só por relevância
//	orm.FromDB[Post](db).Search("conteudo", "kyrux orm").OrderBy("id").All() // relevância, depois id
//
// Suportado nativamente em três drivers, cada um com seu próprio mecanismo
// (o índice é criado pelo makemigrations quando o campo tem kyrux:"fts"):
//   - postgres/pgx: to_tsvector/to_tsquery + índice GIN, ts_rank para ordenar.
//   - mysql: índice FULLTEXT + MATCH...AGAINST (linguagem natural).
//   - sqlite: FTS5 — tabela virtual "<tabela>_<coluna>_fts" (JOIN automático
//     pelo rowid), ordenada pela coluna oculta "rank" do FTS5.
//
// Em qualquer outro driver (sqlserver, oracle) retorna erro — não existe
// fallback silencioso para LIKE, que não é busca full-text de verdade.
func (q *Query[T]) Search(col, term string) *Query[T] {
	if !validIdent(col) {
		q.err = fmt.Errorf("orm: search: identificador inválido: %q", col)
		return q
	}
	f, ok := q.meta.ColToField[col]
	if !ok || !f.FTS {
		q.err = fmt.Errorf("orm: search: coluna %q não está marcada com kyrux:\"fts\" no model %s", col, q.meta.Table)
		return q
	}

	switch q.driver {
	case "postgres", "pgx":
		vec := fmt.Sprintf("to_tsvector('portuguese', %s)", col)
		q.where = append(q.where, whereClause{cond: vec + " @@ plainto_tsquery('portuguese', ?)"})
		q.args = append(q.args, term)
		q.orderBy = []string{fmt.Sprintf("ts_rank(%s, plainto_tsquery('portuguese', ?)) DESC", vec)}
		q.rankArgs = []any{term}
	case "mysql":
		match := fmt.Sprintf("MATCH(%s) AGAINST(? IN NATURAL LANGUAGE MODE)", col)
		q.where = append(q.where, whereClause{cond: match})
		q.args = append(q.args, term)
		q.orderBy = []string{match + " DESC"}
		q.rankArgs = []any{term}
	case "sqlite", "sqlite3":
		pkCol := "id"
		if q.meta.PKField != nil {
			pkCol = q.meta.PKField.Column
		}
		shadow := q.meta.Table + "_" + col + "_fts"
		q.addJoin("INNER", shadow, shadow+".rowid = "+q.meta.Table+"."+pkCol)
		if q.err != nil {
			return q
		}
		q.where = append(q.where, whereClause{cond: shadow + " MATCH ?"})
		q.args = append(q.args, term)
		q.orderBy = []string{shadow + ".rank"}
	default:
		q.err = fmt.Errorf("orm: search: full-text search não é suportado no driver %q (suportado: postgres, pgx, mysql, sqlite)", q.driver)
	}
	return q
}

// OrderBy define a ordenação — aceita múltiplas colunas, como no Django:
//
//	q.OrderBy("criado_em DESC", "id ASC")
func (q *Query[T]) OrderBy(cols ...string) *Query[T] {
	for _, c := range cols {
		if !validIdent(c) {
			q.err = fmt.Errorf("orm: orderby: identificador inválido: %q", c)
			return q
		}
	}
	q.orderBy = append(q.orderBy, cols...)
	return q
}

// Limit define o número máximo de linhas retornadas.
func (q *Query[T]) Limit(n int) *Query[T] {
	q.limit = n
	return q
}

// Offset define o número de linhas a pular — use junto com Limit para paginação.
func (q *Query[T]) Offset(n int) *Query[T] {
	q.offset = n
	return q
}

// ── execução ──────────────────────────────────────────────────────────────────

// rows executa uma leitura (na réplica, quando houver) com o context do
// builder. done fecha as linhas e libera o statement — chame com defer.
func (q *Query[T]) rows(sqlStr string, args []any) (*sql.Rows, func(), error) {
	return queryRows(q.ctx, q.readExec(), sqlStr, args)
}

// scanRow executa a query e escaneia a única linha esperada em dest.
func (q *Query[T]) scanRow(sqlStr string, args []any, dest ...any) error {
	return scanRow(q.ctx, q.readExec(), sqlStr, args, dest...)
}

// fetch executa sqlStr e devolve as linhas como []T, com as relações de With.
func (q *Query[T]) fetch(sqlStr string, args []any) ([]T, error) {
	rows, done, err := q.rows(sqlStr, args)
	if err != nil {
		return nil, err
	}
	items, err := scanRows[T](rows, q.meta)
	done()
	if err != nil {
		return nil, err
	}
	if err := q.loadRelations(items); err != nil {
		return nil, err
	}
	return items, nil
}

// All executa a query e retorna todas as linhas encontradas.
func (q *Query[T]) All() ([]T, error) {
	if q.err != nil {
		return nil, q.err
	}
	sqlStr, args := q.buildSelect(0)
	items, err := q.fetch(sqlStr, args)
	if err != nil {
		return nil, fmt.Errorf("orm: all: %w", err)
	}
	return items, nil
}

// Each itera o resultado em streaming, uma linha por vez — memória O(1),
// indicado para result sets grandes (equivalente ao iterator() do Django).
// fn devolvendo erro interrompe a iteração e propaga o erro. Com With, use
// Chunk (Each carregaria as relações linha a linha, o próprio N+1).
func (q *Query[T]) Each(fn func(*T) error) error {
	if q.err != nil {
		return q.err
	}
	if len(q.with) > 0 {
		return fmt.Errorf("orm: each: With não é suportado em Each — use Chunk")
	}
	sqlStr, args := q.buildSelect(0)
	rows, done, err := q.rows(sqlStr, args)
	if err != nil {
		return fmt.Errorf("orm: each: %w", err)
	}
	defer done()
	return eachRow(rows, q.meta, fn)
}

// Chunk percorre o resultado em blocos de size linhas, ordenados pela PK
// (paginação por keyset: o custo por bloco não cresce), chamando fn com cada
// bloco — para processar tabelas grandes com memória limitada e, ao
// contrário de Each, sem segurar uma conexão aberta durante o processamento.
// fn devolvendo erro interrompe. Os filtros Where valem; o OrderBy é
// substituído pela PK.
func (q *Query[T]) Chunk(size int, fn func([]T) error) error {
	if q.err != nil {
		return q.err
	}
	if q.meta.PKField == nil {
		return fmt.Errorf("orm: chunk: model %s sem kyrux:\"pk\"", q.meta.Table)
	}
	var cursor any
	for {
		page, err := q.PaginateAfter(q.meta.PKField.Column, cursor, false, size)
		if err != nil {
			return fmt.Errorf("orm: chunk: %w", err)
		}
		if len(page.Items) > 0 {
			if err := fn(page.Items); err != nil {
				return err
			}
		}
		if !page.HasNext {
			return nil
		}
		cursor = page.NextCursor
	}
}

// Pluck devolve os valores de uma coluna como []V (um SELECT só daquela
// coluna, sem montar structs):
//
//	emails, err := orm.Pluck[User, string](orm.FromDB[User](db).WhereEq("is_active", true), "email")
func Pluck[T any, V any](q *Query[T], col string) ([]V, error) {
	if q.err != nil {
		return nil, q.err
	}
	if !validIdent(col) {
		return nil, fmt.Errorf("orm: pluck: identificador inválido: %q", col)
	}
	rq := *q
	rq.cols = []string{col}
	sqlStr, args := rq.buildSelect(0)
	rows, done, err := rq.rows(sqlStr, args)
	if err != nil {
		return nil, fmt.Errorf("orm: pluck: %w", err)
	}
	defer done()
	var out []V
	f, encrypted := q.meta.ColToField[col]
	encrypted = encrypted && f.IsEncrypt
	for rows.Next() {
		var v V
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("orm: pluck: %w", err)
		}
		if encrypted {
			if err := decryptField(reflect.ValueOf(&v).Elem()); err != nil {
				return nil, fmt.Errorf("orm: pluck: decrypt coluna %s: %w", col, err)
			}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orm: pluck: %w", err)
	}
	return out, nil
}

// First retorna a primeira linha encontrada.
// Retorna sql.ErrNoRows se nenhuma linha corresponder.
func (q *Query[T]) First() (*T, error) {
	if q.err != nil {
		return nil, q.err
	}
	sqlStr, args := q.buildSelect(1)
	results, err := q.fetch(sqlStr, args)
	if err != nil {
		return nil, fmt.Errorf("orm: first: %w", err)
	}
	if len(results) == 0 {
		return nil, sql.ErrNoRows
	}
	return &results[0], nil
}

// Last retorna a última linha segundo a ordenação atual (invertida).
// Sem OrderBy, usa a chave primária em ordem decrescente.
func (q *Query[T]) Last() (*T, error) {
	rq := *q
	rq.orderBy = reverseOrder(q.orderBy, q.meta)
	return rq.First()
}

// reverseOrder inverte a direção de cada termo do ORDER BY.
func reverseOrder(terms []string, meta *ModelMeta) []string {
	if len(terms) == 0 {
		if meta.PKField != nil {
			return []string{meta.PKField.Column + " DESC"}
		}
		return nil
	}
	out := make([]string, len(terms))
	for i, t := range terms {
		t = strings.TrimSpace(t)
		u := strings.ToUpper(t)
		switch {
		case strings.HasSuffix(u, " DESC"):
			out[i] = strings.TrimSpace(t[:len(t)-5]) + " ASC"
		case strings.HasSuffix(u, " ASC"):
			out[i] = strings.TrimSpace(t[:len(t)-4]) + " DESC"
		default:
			out[i] = t + " DESC"
		}
	}
	return out
}

// Exists reporta se ao menos uma linha corresponde ao filtro atual —
// mais barato que Count() (SELECT 1 ... LIMIT 1).
func (q *Query[T]) Exists() (bool, error) {
	if q.err != nil {
		return false, q.err
	}
	var sb strings.Builder
	sb.WriteString("SELECT 1")
	q.writeFrom(&sb)
	q.writeWhere(&sb)
	args := dialectOf(q.driver).writeLimit(&sb, false, 1, 0, append([]any{}, q.args...))
	var one int
	err := q.scanRow(rewritePlaceholders(q.driver, sb.String()), args, &one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("orm: exists: %w", err)
	}
	return true, nil
}

// Count retorna o número de linhas que correspondem ao filtro atual.
func (q *Query[T]) Count() (int64, error) {
	if q.err != nil {
		return 0, q.err
	}
	var sb strings.Builder
	sb.WriteString("SELECT COUNT(*)")
	q.writeFrom(&sb)
	q.writeWhere(&sb)
	var n int64
	if err := q.scanRow(rewritePlaceholders(q.driver, sb.String()), q.args, &n); err != nil {
		return 0, fmt.Errorf("orm: count: %w", err)
	}
	return n, nil
}

// aggregate executa uma função de agregação SQL sobre a coluna.
func (q *Query[T]) aggregate(fn, col string) (float64, error) {
	if q.err != nil {
		return 0, q.err
	}
	if !validIdent(col) {
		return 0, fmt.Errorf("orm: %s: identificador inválido: %q", strings.ToLower(fn), col)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "SELECT %s(%s)", fn, col)
	q.writeFrom(&sb)
	q.writeWhere(&sb)
	var v sql.NullFloat64
	if err := q.scanRow(rewritePlaceholders(q.driver, sb.String()), q.args, &v); err != nil {
		return 0, fmt.Errorf("orm: %s: %w", strings.ToLower(fn), err)
	}
	return v.Float64, nil
}

// Sum/Avg/Min/Max agregam uma coluna numérica respeitando o filtro atual.
// Sem linhas correspondentes (NULL), retornam 0.
func (q *Query[T]) Sum(col string) (float64, error) { return q.aggregate("SUM", col) }
func (q *Query[T]) Avg(col string) (float64, error) { return q.aggregate("AVG", col) }
func (q *Query[T]) Min(col string) (float64, error) { return q.aggregate("MIN", col) }
func (q *Query[T]) Max(col string) (float64, error) { return q.aggregate("MAX", col) }

// Update atualiza as colunas de values para as linhas que correspondem ao WHERE.
// Exige ao menos uma cláusula WHERE para evitar atualizações acidentais globais.
// Campos com tag autonow ausentes de values recebem CURRENT_TIMESTAMP.
func (q *Query[T]) Update(values map[string]any) error {
	if q.err != nil {
		return q.err
	}
	if len(q.where) == 0 {
		return fmt.Errorf("orm: update sem WHERE não é permitido")
	}
	if len(q.joins) > 0 {
		return fmt.Errorf("orm: update com JOIN não é suportado — filtre por subquery no Where")
	}

	colMeta := q.meta.ColToField
	for col := range values {
		if _, ok := colMeta[col]; !ok {
			return fmt.Errorf("orm: update: coluna desconhecida: %q", col)
		}
	}

	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	setClauses := make([]string, 0, len(keys)+1)
	args := make([]any, 0, len(keys)+len(q.args))
	for _, col := range keys {
		setClauses = append(setClauses, col+" = ?")
		val := values[col]
		// Fail-closed: erro no hash/encrypt aborta o UPDATE — jamais
		// gravar plaintext numa coluna marcada como sensível.
		// Hash: todo valor string recebe hash; só crypton.Hashed passa como
		// está (ver protectValue).
		if f, ok := colMeta[col]; ok && (f.IsHash || f.IsEncrypt) {
			var err error
			if val, err = protectValue(f, val, false); err != nil {
				return fmt.Errorf("orm: update: %w", err)
			}
		}
		args = append(args, val)
	}

	// autonow: campos como updated_at são atualizados automaticamente
	// quando não vierem explícitos em values.
	for _, f := range q.meta.Fields {
		if f.IsAutoNow {
			if _, present := values[f.Column]; !present {
				setClauses = append(setClauses, f.Column+" = CURRENT_TIMESTAMP")
			}
		}
	}

	args = append(args, q.args...)

	var sb strings.Builder
	sb.WriteString("UPDATE ")
	sb.WriteString(qualifiedTable(q.driver, q.schema, q.meta.Table))
	sb.WriteString(" SET ")
	sb.WriteString(strings.Join(setClauses, ", "))
	q.writeWhere(&sb)
	if _, err := execSQL(q.ctx, q.exec, rewritePlaceholders(q.driver, sb.String()), args); err != nil {
		return fmt.Errorf("orm: update: %w", err)
	}
	return nil
}

// Increment soma by à coluna numérica col nas linhas do WHERE, de forma
// atômica no banco (SET col = col + ?) — sem a corrida de ler, somar em Go e
// gravar. Exige WHERE. Campos autonow recebem CURRENT_TIMESTAMP.
//
//	err := orm.FromDB[Produto](db).WhereEq("id", 7).Increment("estoque", 3)
func (q *Query[T]) Increment(col string, by any) error { return q.addTo(col, "+", by) }

// Decrement subtrai by da coluna numérica col — ver Increment.
func (q *Query[T]) Decrement(col string, by any) error { return q.addTo(col, "-", by) }

func (q *Query[T]) addTo(col, op string, by any) error {
	if q.err != nil {
		return q.err
	}
	if len(q.where) == 0 {
		return fmt.Errorf("orm: increment/decrement sem WHERE não é permitido")
	}
	if len(q.joins) > 0 {
		return fmt.Errorf("orm: increment/decrement com JOIN não é suportado")
	}
	f, ok := q.meta.ColToField[col]
	if !ok {
		return fmt.Errorf("orm: increment/decrement: coluna desconhecida: %q", col)
	}
	if f.IsHash || f.IsEncrypt || f.IsPK {
		return fmt.Errorf("orm: increment/decrement: coluna %q não é numérica comum", col)
	}
	sets := []string{col + " = " + col + " " + op + " ?"}
	for _, af := range q.meta.Fields {
		if af.IsAutoNow && af.Column != col {
			sets = append(sets, af.Column+" = CURRENT_TIMESTAMP")
		}
	}
	var sb strings.Builder
	sb.WriteString("UPDATE ")
	sb.WriteString(qualifiedTable(q.driver, q.schema, q.meta.Table))
	sb.WriteString(" SET ")
	sb.WriteString(strings.Join(sets, ", "))
	q.writeWhere(&sb)
	args := append([]any{by}, q.args...)
	if _, err := execSQL(q.ctx, q.exec, rewritePlaceholders(q.driver, sb.String()), args); err != nil {
		return fmt.Errorf("orm: increment/decrement: %w", err)
	}
	return nil
}

// WithTrashed inclui as linhas apagadas com soft delete (kyrux:"softdelete").
func (q *Query[T]) WithTrashed() *Query[T] { q.trashed = withTrashed; return q }

// OnlyTrashed traz só as linhas apagadas com soft delete.
func (q *Query[T]) OnlyTrashed() *Query[T] { q.trashed = onlyTrashed; return q }

// Restore desfaz o soft delete das linhas apagadas que correspondem ao WHERE.
func (q *Query[T]) Restore() error {
	sd := q.meta.SoftDelete
	if sd == nil {
		return fmt.Errorf("orm: restore: %s não tem campo kyrux:\"softdelete\"", q.meta.Table)
	}
	q.trashed = onlyTrashed
	return q.setSoftDeleted("restore", "NULL")
}

// ForceDelete apaga as linhas de verdade, mesmo em models com soft delete.
// Para apagar também as já marcadas, use WithTrashed().Where(...).ForceDelete().
func (q *Query[T]) ForceDelete() error { return q.hardDelete() }

func (q *Query[T]) setSoftDeleted(op, value string) error {
	if q.err != nil {
		return q.err
	}
	if len(q.where) == 0 {
		return fmt.Errorf("orm: %s sem WHERE não é permitido", op)
	}
	if len(q.joins) > 0 {
		return fmt.Errorf("orm: %s com JOIN não é suportado", op)
	}
	var sb strings.Builder
	sb.WriteString("UPDATE ")
	sb.WriteString(qualifiedTable(q.driver, q.schema, q.meta.Table))
	sb.WriteString(" SET " + q.meta.SoftDelete.Column + " = " + value)
	q.writeWhere(&sb)
	if _, err := execSQL(q.ctx, q.exec, rewritePlaceholders(q.driver, sb.String()), q.args); err != nil {
		return fmt.Errorf("orm: %s: %w", op, err)
	}
	return nil
}

// Delete remove as linhas que correspondem ao WHERE. Em models com
// kyrux:"softdelete", só marca a data (ver ForceDelete e Restore).
// Exige ao menos uma cláusula WHERE para evitar deleções acidentais globais.
func (q *Query[T]) Delete() error {
	if q.meta.SoftDelete != nil {
		return q.setSoftDeleted("delete", "CURRENT_TIMESTAMP")
	}
	return q.hardDelete()
}

func (q *Query[T]) hardDelete() error {
	if q.err != nil {
		return q.err
	}
	if len(q.where) == 0 {
		return fmt.Errorf("orm: delete sem WHERE não é permitido")
	}
	if len(q.joins) > 0 {
		return fmt.Errorf("orm: delete com JOIN não é suportado — filtre por subquery no Where")
	}
	var sb strings.Builder
	sb.WriteString("DELETE FROM ")
	sb.WriteString(qualifiedTable(q.driver, q.schema, q.meta.Table))
	q.writeWhere(&sb)
	if _, err := execSQL(q.ctx, q.exec, rewritePlaceholders(q.driver, sb.String()), q.args); err != nil {
		return fmt.Errorf("orm: delete: %w", err)
	}
	return nil
}

// GetOrCreate devolve a primeira linha do filtro atual; se não existir,
// insere defaults e o devolve com created=true.
//
// Como o Where é SQL livre, os campos do filtro NÃO são copiados para
// defaults — preencha defaults com todos os valores do novo registro,
// incluindo os usados no filtro (equivalente ao get_or_create do Django).
//
// Corrida: o intervalo entre o First() e o Create() não é atômico — duas
// chamadas concorrentes podem ambas cair no ramo de criação. Se as colunas
// do filtro tiverem uma constraint UNIQUE no banco, uma das duas falha por
// violação de unicidade e GetOrCreate refaz o lookup automaticamente,
// devolvendo a linha criada pela outra (created=false). SEM essa constraint,
// a corrida gera uma linha duplicada — GetOrCreate não substitui um índice
// único quando unicidade é uma garantia real de negócio.
func (q *Query[T]) GetOrCreate(defaults *T) (obj *T, created bool, err error) {
	obj, err = q.First()
	if err == nil {
		return obj, false, nil
	}
	if err != sql.ErrNoRows {
		return nil, false, err
	}
	if err := createInto(q.target(), defaults); err != nil {
		if isUniqueViolation(err) {
			// Relê no primário: a réplica pode ainda não ter a linha.
			rq := *q
			rq.primary = true
			if obj, ferr := rq.First(); ferr == nil {
				return obj, false, nil
			}
		}
		return nil, false, err
	}
	return defaults, true, nil
}

// UpdateOrCreate atualiza as linhas do filtro com values; se nenhuma existir,
// insere defaults (created=true). Equivalente ao update_or_create do Django.
//
// Mesma ressalva de corrida que GetOrCreate: se o Create() concorrente falhar
// por violação de unicidade, UpdateOrCreate refaz como Update (created=false)
// em vez de propagar o erro — mas isso só protege de verdade quando as
// colunas do filtro têm constraint UNIQUE no banco.
func (q *Query[T]) UpdateOrCreate(values map[string]any, defaults *T) (created bool, err error) {
	pq := *q
	pq.primary = true // decisão de escrita: lê do primário
	exists, err := pq.Exists()
	if err != nil {
		return false, err
	}
	if exists {
		return false, q.Update(values)
	}
	if err := createInto(q.target(), defaults); err != nil {
		if isUniqueViolation(err) {
			return false, q.Update(values)
		}
		return false, err
	}
	return true, nil
}

// maxPageSize limita pageSize em Paginate/PaginateNoCount/PaginateAfter —
// sem isso, um pageSize extremo (ou vindo direto de query string sem
// validação) gera um LIMIT/OFFSET absurdo e um result set gigante em
// memória. Não limita page: offset é calculado com aritmética que satura
// em math.MaxInt em vez de estourar (uma page muito grande só resulta em
// nenhuma linha, não em comportamento indefinido).
const maxPageSize = 1000

// clampPaging normaliza page/pageSize e evita overflow em (page-1)*pageSize.
func clampPaging(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	if maxPage := math.MaxInt/pageSize + 1; page > maxPage {
		page = maxPage
	}
	return page, pageSize
}

// Page contém o resultado paginado de uma consulta.
type Page[T any] struct {
	Items      []T
	Total      int64
	Page       int
	PageSize   int
	TotalPages int
	HasNext    bool
	HasPrev    bool
}

// Paginate executa a consulta com paginação e retorna uma Page[T] com dados e metadados.
// page começa em 1; pageSize define o número de itens por página, limitado
// a maxPageSize (valores maiores são silenciosamente reduzidos ao limite —
// importante quando page/pageSize vêm direto de query string do request).
// Os filtros Where e OrderBy aplicados antes são respeitados.
//
// Para tabelas muito grandes, onde o custo de OFFSET cresce com a posição
// da página, considere PaginateAfter (keyset pagination).
func (q *Query[T]) Paginate(page, pageSize int) (Page[T], error) {
	if q.err != nil {
		return Page[T]{}, q.err
	}
	page, pageSize = clampPaging(page, pageSize)

	total, err := q.Count()
	if err != nil {
		return Page[T]{}, fmt.Errorf("orm: paginate: %w", err)
	}

	totalPages := int((total + int64(pageSize) - 1) / int64(pageSize))
	if totalPages == 0 {
		totalPages = 1
	}

	offset := (page - 1) * pageSize
	sqlStr, args := q.buildSelectPage(pageSize, offset)
	items, err := q.fetch(sqlStr, args)
	if err != nil {
		return Page[T]{}, fmt.Errorf("orm: paginate: %w", err)
	}

	return Page[T]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
		HasNext:    page < totalPages,
		HasPrev:    page > 1,
	}, nil
}

// PaginateNoCount pagina sem executar COUNT(*) — indicado para tabelas
// grandes e feeds infinitos, onde o count exato não importa e custa caro.
// Busca pageSize+1 linhas para inferir HasNext; Total e TotalPages ficam
// em -1 e 0 (desconhecidos). Para paginação com total exato, use Paginate.
func (q *Query[T]) PaginateNoCount(page, pageSize int) (Page[T], error) {
	if q.err != nil {
		return Page[T]{}, q.err
	}
	page, pageSize = clampPaging(page, pageSize)

	offset := (page - 1) * pageSize
	sqlStr, args := q.buildSelectPage(pageSize+1, offset)
	items, err := q.fetch(sqlStr, args)
	if err != nil {
		return Page[T]{}, fmt.Errorf("orm: paginate: %w", err)
	}

	hasNext := len(items) > pageSize
	if hasNext {
		items = items[:pageSize]
	}

	return Page[T]{
		Items:      items,
		Total:      -1,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: 0,
		HasNext:    hasNext,
		HasPrev:    page > 1,
	}, nil
}

// KeysetPage contém uma página de resultados de PaginateAfter, mais o
// cursor para buscar a próxima.
type KeysetPage[T any] struct {
	Items      []T
	NextCursor any // valor de col na última linha da página; nil se HasNext for false
	HasNext    bool
}

// PaginateAfter pagina por keyset (cursor) em vez de OFFSET — o custo por
// página não cresce com a posição, ao contrário de Paginate/PaginateNoCount,
// que ficam mais lentas conforme offset aumenta (o banco ainda precisa
// varrer e descartar as linhas puladas). Prefira PaginateAfter para tabelas
// grandes e feeds/scroll infinito; use Paginate quando precisar de números
// de página e Total/TotalPages exatos.
//
// col deve ser uma coluna com valores únicos e ordenáveis (tipicamente a PK
// ou uma coluna autonow como criado_em); after é o NextCursor da página
// anterior (nil ou zero value na primeira). Os filtros Where já aplicados
// continuam valendo; PaginateAfter adiciona "col > ?" (ou "col < ?" com
// desc=true) e ordena por col — não combine com um OrderBy próprio na
// mesma query, pois PaginateAfter substitui a ordenação por col.
//
//	page, err := orm.From[Post]("default").Where("publicado = ?", true).
//	    PaginateAfter("id", cursor, false, 20)
//	// próxima chamada: PaginateAfter("id", page.NextCursor, false, 20)
func (q *Query[T]) PaginateAfter(col string, after any, desc bool, limit int) (KeysetPage[T], error) {
	if q.err != nil {
		return KeysetPage[T]{}, q.err
	}
	if !validIdent(col) {
		return KeysetPage[T]{}, fmt.Errorf("orm: paginateafter: identificador inválido: %q", col)
	}
	f, ok := q.meta.ColToField[col]
	if !ok {
		return KeysetPage[T]{}, fmt.Errorf("orm: paginateafter: coluna desconhecida: %q", col)
	}
	if limit < 1 {
		limit = 10
	}
	if limit > maxPageSize {
		limit = maxPageSize
	}

	op, order := ">", col+" ASC"
	if desc {
		op, order = "<", col+" DESC"
	}

	rq := *q
	if after != nil && !isZeroValue(after) {
		rq.where = append(append([]whereClause{}, q.where...), whereClause{cond: col + " " + op + " ?"})
		rq.args = append(append([]any{}, q.args...), after)
	}
	rq.orderBy = []string{order}

	sqlStr, args := rq.buildSelect(limit + 1)
	items, err := rq.fetch(sqlStr, args)
	if err != nil {
		return KeysetPage[T]{}, fmt.Errorf("orm: paginateafter: %w", err)
	}

	hasNext := len(items) > limit
	if hasNext {
		items = items[:limit]
	}

	var next any
	if hasNext && len(items) > 0 {
		next = reflect.ValueOf(items[len(items)-1]).Field(f.GoIndex).Interface()
	}

	return KeysetPage[T]{Items: items, NextCursor: next, HasNext: hasNext}, nil
}

// ── construção de SQL ─────────────────────────────────────────────────────────

// writeWhere escreve a cláusula WHERE com cada condição parentesizada e,
// em models com soft delete, o filtro das linhas apagadas.
func (q *Query[T]) writeWhere(sb *strings.Builder) {
	scope := q.softScope()
	if len(q.where) == 0 {
		if scope != "" {
			sb.WriteString(" WHERE " + scope)
		}
		return
	}
	sb.WriteString(" WHERE ")
	if scope != "" {
		sb.WriteByte('(')
		defer sb.WriteString(") AND " + scope)
	}
	for i, w := range q.where {
		if i > 0 {
			if w.or {
				sb.WriteString(" OR ")
			} else {
				sb.WriteString(" AND ")
			}
		}
		sb.WriteByte('(')
		sb.WriteString(w.cond)
		sb.WriteByte(')')
	}
}

// softScope devolve a condição do soft delete ("" sem soft delete ou com WithTrashed).
func (q *Query[T]) softScope() string {
	sd := q.meta.SoftDelete
	if sd == nil || q.trashed == withTrashed {
		return ""
	}
	col := sd.Column
	if len(q.joins) > 0 {
		col = q.meta.Table + "." + col
	}
	if q.trashed == onlyTrashed {
		return col + " IS NOT NULL"
	}
	return col + " IS NULL"
}

// writeFrom escreve "FROM tabela" seguido das cláusulas de JOIN.
func (q *Query[T]) writeFrom(sb *strings.Builder) {
	sb.WriteString(" FROM ")
	sb.WriteString(qualifiedTable(q.driver, q.schema, q.meta.Table))
	for _, j := range q.joins {
		sb.WriteByte(' ')
		sb.WriteString(j)
	}
}

func (q *Query[T]) writeSelectHead(sb *strings.Builder) {
	sb.WriteString("SELECT ")
	if q.distinct {
		sb.WriteString("DISTINCT ")
	}
	if len(q.cols) > 0 {
		for i, c := range q.cols {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(c)
		}
	} else if len(q.joins) > 0 {
		// Com JOIN, seleciona só as colunas da tabela base — o scan em T
		// não colide com colunas homônimas das tabelas juntadas.
		sb.WriteString(q.meta.Table)
		sb.WriteString(".*")
	} else {
		sb.WriteByte('*')
	}
	q.writeFrom(sb)
}

func (q *Query[T]) writeOrderBy(sb *strings.Builder) {
	if len(q.orderBy) > 0 {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(strings.Join(q.orderBy, ", "))
	}
}

// buildSelect monta o SQL SELECT respeitando os filtros, ordem e limite.
// O parâmetro forceLimit substitui q.limit quando > 0 (usado por First).
func (q *Query[T]) buildSelect(forceLimit int) (string, []any) {
	lim := q.limit
	if forceLimit > 0 {
		lim = forceLimit
	}
	return q.buildSelectLimit(lim, q.offset)
}

// buildSelectPage monta o SELECT de uma página: LIMIT e OFFSET sempre
// presentes (mesmo na primeira página), para o SQL ser idêntico entre
// páginas e o statement em cache ser reaproveitado.
func (q *Query[T]) buildSelectPage(lim, offset int) (string, []any) {
	if offset == 0 {
		offset = -1 // writeLimit: força OFFSET 0
	}
	return q.buildSelectLimit(lim, offset)
}

// buildSelectLimit monta o SELECT com LIMIT/OFFSET informados (no formato
// do banco), ignorando q.limit e q.offset. LIMIT/OFFSET vão como
// placeholders, para o cache de prepared statements reaproveitar o SQL.
func (q *Query[T]) buildSelectLimit(lim, offset int) (string, []any) {
	var sb strings.Builder
	q.writeSelectHead(&sb)
	q.writeWhere(&sb)
	q.writeOrderBy(&sb)
	args := q.args
	if len(q.rankArgs) > 0 || lim > 0 || offset != 0 {
		args = append(make([]any, 0, len(q.args)+len(q.rankArgs)+2), q.args...)
		args = append(args, q.rankArgs...)
	}
	args = dialectOf(q.driver).writeLimit(&sb, len(q.orderBy) > 0, lim, offset, args)
	return rewritePlaceholders(q.driver, sb.String()), args
}

// target devolve o destino de escrita do builder (conexão ou transação).
func (q *Query[T]) target() target {
	return target{ctx: q.ctx, exec: q.exec, driver: q.driver, schema: q.schema}
}

// compile-time: *database.DB e *database.Tx satisfazem sqlExec.
var (
	_ sqlExec = (*database.DB)(nil)
	_ sqlExec = (*database.Tx)(nil)
)
