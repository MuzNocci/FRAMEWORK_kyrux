package orm

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kyrux/core/database"
	"kyrux/core/security/crypton"
)

// openFileDB abre um SQLite em arquivo (todas as conexões do pool veem o
// mesmo banco, ao contrário de ":memory:").
func openFileDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open("sqlite", filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// ── dialetos ──────────────────────────────────────────────────────────────────

func TestRewritePlaceholdersPorDriver(t *testing.T) {
	q := "SELECT * FROM t WHERE a = ? AND b = ?"
	cases := map[string]string{
		"postgres":  "SELECT * FROM t WHERE a = $1 AND b = $2",
		"sqlserver": "SELECT * FROM t WHERE a = @p1 AND b = @p2",
		"oracle":    "SELECT * FROM t WHERE a = :1 AND b = :2",
		"mysql":     q,
		"sqlite":    q,
	}
	for drv, want := range cases {
		if got := rewritePlaceholders(drv, q); got != want {
			t.Errorf("%s: got %q, want %q", drv, got, want)
		}
	}
}

func TestRewritePlaceholdersPulaLiteraisEComentarios(t *testing.T) {
	q := `SELECT '?quem?' AS x, "col?" FROM t -- comentário ?
WHERE a = ? /* bloco ? */ AND b = 'it''s ?' AND c = ?`
	got := rewritePlaceholders("postgres", q)
	want := `SELECT '?quem?' AS x, "col?" FROM t -- comentário ?
WHERE a = $1 /* bloco ? */ AND b = 'it''s ?' AND c = $2`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRewritePlaceholdersEscapeJSONB(t *testing.T) {
	got := rewritePlaceholders("postgres", "SELECT * FROM t WHERE dados ?? ? AND tags ??| ?")
	want := "SELECT * FROM t WHERE dados ? $1 AND tags ?| $2"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// Nos drivers com "?" nativo, "??" também vira "?" literal.
	if got := rewritePlaceholders("mysql", "a ?? ?"); got != "a ? ?" {
		t.Errorf("mysql: got %q", got)
	}
}

func TestLimitOffsetSQLServerEOracle(t *testing.T) {
	ss, args := newTestQuery("sqlserver").Where("nome = ?", "x").Limit(10).Offset(20).buildSelect(0)
	if want := "SELECT * FROM produto_testes WHERE (nome = @p1) ORDER BY (SELECT NULL) OFFSET @p2 ROWS FETCH NEXT @p3 ROWS ONLY"; ss != want {
		t.Errorf("sqlserver:\n got %s\nwant %s", ss, want)
	}
	if len(args) != 3 || args[1] != 20 || args[2] != 10 {
		t.Errorf("sqlserver args (offset antes do limit): %v", args)
	}

	ss, args = newTestQuery("sqlserver").OrderBy("id").buildSelect(1)
	if want := "SELECT * FROM produto_testes ORDER BY id OFFSET @p1 ROWS FETCH NEXT @p2 ROWS ONLY"; ss != want {
		t.Errorf("sqlserver first:\n got %s\nwant %s", ss, want)
	}
	if len(args) != 2 || args[0] != 0 || args[1] != 1 {
		t.Errorf("sqlserver first args: %v", args)
	}

	or, args := newTestQuery("oracle").Limit(5).Offset(15).buildSelect(0)
	if want := "SELECT * FROM produto_testes OFFSET :1 ROWS FETCH NEXT :2 ROWS ONLY"; or != want {
		t.Errorf("oracle:\n got %s\nwant %s", or, want)
	}
	if len(args) != 2 || args[0] != 15 || args[1] != 5 {
		t.Errorf("oracle args: %v", args)
	}
}

func TestOffsetSemLimitMySQLSQLite(t *testing.T) {
	my, _ := newTestQuery("mysql").Offset(5).buildSelect(0)
	if !strings.Contains(my, "LIMIT 18446744073709551615 OFFSET ?") {
		t.Errorf("mysql: %s", my)
	}
	lite, _ := newTestQuery("sqlite").Offset(5).buildSelect(0)
	if !strings.Contains(lite, "LIMIT -1 OFFSET ?") {
		t.Errorf("sqlite: %s", lite)
	}
}

func TestWhereInOracleQuebraEm1000(t *testing.T) {
	ids := make([]int, 1500)
	for i := range ids {
		ids[i] = i
	}
	sqlStr, args := newTestQuery("oracle").WhereIn("id", ids).buildSelect(0)
	if strings.Count(sqlStr, "id IN (") != 2 || !strings.Contains(sqlStr, ") OR id IN (") {
		t.Errorf("esperava dois IN ligados por OR, sql com %d bytes", len(sqlStr))
	}
	if len(args) != 1536 { // arredondado para múltiplo de 256
		t.Errorf("args: %d", len(args))
	}
}

type mssqlErr struct{ n int32 }

func (e mssqlErr) Error() string         { return "mssql" }
func (e mssqlErr) SQLErrorNumber() int32 { return e.n }

type pgxErr struct{ code string }

func (e pgxErr) Error() string    { return "pgx" }
func (e pgxErr) SQLState() string { return e.code }

func TestIsUniqueViolationOutrosDrivers(t *testing.T) {
	if !isUniqueViolation(mssqlErr{2627}) || !isUniqueViolation(mssqlErr{2601}) {
		t.Error("SQL Server 2627/2601 deveria ser unique violation")
	}
	if isUniqueViolation(mssqlErr{547}) {
		t.Error("SQL Server 547 (FK) não é unique violation")
	}
	if !isUniqueViolation(pgxErr{"23505"}) {
		t.Error("pgx 23505 deveria ser unique violation")
	}
	if !isUniqueViolation(errors.New("ORA-00001: unique constraint (X.Y) violated")) {
		t.Error("ORA-00001 deveria ser unique violation")
	}
}

// ── schema ────────────────────────────────────────────────────────────────────

func TestWithSchemaRecusaNomeInvalido(t *testing.T) {
	db := openFileDB(t)
	defer func() {
		if recover() == nil {
			t.Error("WithSchema com SQL no nome deveria dar panic")
		}
	}()
	db.WithSchema("x; DROP TABLE users; --")
}

func TestSchemaInvalidoNoStructViraErro(t *testing.T) {
	db := openFileDB(t)
	bad := &database.DB{DB: db.DB, Driver: "postgres", Schema: "a.b"}
	if _, err := FromDB[produtoTeste](bad).All(); !errors.Is(err, database.ErrInvalidSchema) {
		t.Errorf("esperava ErrInvalidSchema, veio %v", err)
	}
	if err := Create(bad, &produtoTeste{Nome: "x"}); !errors.Is(err, database.ErrInvalidSchema) {
		t.Errorf("Create: esperava ErrInvalidSchema, veio %v", err)
	}
}

func TestSchemaVaiEntreAspas(t *testing.T) {
	q := newTestQuery("postgres")
	q.schema = "Tenant_A"
	got, _ := q.buildSelect(0)
	if want := `SELECT * FROM "tenant_a".produto_testes`; got != want {
		t.Errorf("got %s", got)
	}
}

// ── recursos novos sobre SQLite ──────────────────────────────────────────────

type estoqueTeste struct {
	ID      int64  `kyrux:"pk"`
	SKU     string `kyrux:"size:20,unique"`
	Qtd     int64
	Versao  int64   `kyrux:"version"`
	Segredo *string `kyrux:"encrypt"`
}

type autorTeste struct {
	ID    int64 `kyrux:"pk"`
	Nome  string
	Posts []postTeste `kyrux:"rel:autor_id"`
}

type postTeste struct {
	ID      int64 `kyrux:"pk"`
	Titulo  string
	AutorID int64       `kyrux:"fk:autor_testes"`
	Autor   *autorTeste `kyrux:"rel:autor_id"`
}

func setupEstoque(t *testing.T) *database.DB {
	t.Helper()
	db := openFileDB(t)
	if err := EnsureSQLiteTable[estoqueTeste](db); err != nil {
		t.Fatal(err)
	}
	crypton.SetEncryptionKey("chave-de-teste-com-tamanho-suficiente")
	t.Cleanup(func() { crypton.SetEncryptionKey("") })
	return db
}

func TestUpsertInsereEAtualiza(t *testing.T) {
	db := setupEstoque(t)
	e := &estoqueTeste{SKU: "A1", Qtd: 10}
	if err := Upsert(db, e, []string{"sku"}, "qtd"); err != nil {
		t.Fatal(err)
	}
	if e.ID == 0 {
		t.Error("PK deveria voltar no insert")
	}
	e2 := &estoqueTeste{SKU: "A1", Qtd: 99}
	if err := Upsert(db, e2, []string{"sku"}, "qtd"); err != nil {
		t.Fatal(err)
	}
	if e2.ID != e.ID {
		t.Errorf("conflito deveria devolver a PK existente: %d != %d", e2.ID, e.ID)
	}
	n, _ := FromDB[estoqueTeste](db).Count()
	got, _ := FromDB[estoqueTeste](db).WhereEq("sku", "A1").First()
	if n != 1 || got.Qtd != 99 {
		t.Errorf("esperava 1 linha com qtd 99, veio %d linhas, qtd %d", n, got.Qtd)
	}
}

func TestSaveTravaOtimista(t *testing.T) {
	db := setupEstoque(t)
	e := &estoqueTeste{SKU: "B", Qtd: 1}
	if err := Create(db, e); err != nil {
		t.Fatal(err)
	}
	if e.Versao != 1 {
		t.Fatalf("versão inicial deveria ser 1, veio %d", e.Versao)
	}
	a, _ := FromDB[estoqueTeste](db).WhereEq("id", e.ID).First()
	b, _ := FromDB[estoqueTeste](db).WhereEq("id", e.ID).First()

	a.Qtd = 5
	if err := Save(db, a); err != nil {
		t.Fatal(err)
	}
	if a.Versao != 2 {
		t.Errorf("Save deveria incrementar a versão no struct: %d", a.Versao)
	}
	b.Qtd = 7
	if err := Save(db, b); !errors.Is(err, ErrStaleObject) {
		t.Errorf("segundo Save com versão velha deveria dar ErrStaleObject, veio %v", err)
	}
	final, _ := FromDB[estoqueTeste](db).WhereEq("id", e.ID).First()
	if final.Qtd != 5 {
		t.Errorf("valor final deveria ser o do primeiro Save: %d", final.Qtd)
	}
}

func TestIncrementDecrementPluckChunk(t *testing.T) {
	db := setupEstoque(t)
	for i, sku := range []string{"a", "b", "c", "d", "e"} {
		if err := Create(db, &estoqueTeste{SKU: sku, Qtd: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := FromDB[estoqueTeste](db).WhereEq("sku", "a").Increment("qtd", 10); err != nil {
		t.Fatal(err)
	}
	if err := FromDB[estoqueTeste](db).WhereEq("sku", "b").Decrement("qtd", 3); err != nil {
		t.Fatal(err)
	}
	if err := FromDB[estoqueTeste](db).Increment("qtd", 1); err == nil {
		t.Error("Increment sem WHERE deveria falhar")
	}
	qtds, err := Pluck[estoqueTeste, int64](FromDB[estoqueTeste](db).OrderBy("sku"), "qtd")
	if err != nil {
		t.Fatal(err)
	}
	if len(qtds) != 5 || qtds[0] != 10 || qtds[1] != -2 {
		t.Errorf("pluck: %v", qtds)
	}

	var total, blocos int
	err = FromDB[estoqueTeste](db).Chunk(2, func(items []estoqueTeste) error {
		blocos++
		total += len(items)
		return nil
	})
	if err != nil || total != 5 || blocos != 3 {
		t.Errorf("chunk: err=%v total=%d blocos=%d", err, total, blocos)
	}
}

func TestEncryptPonteiroNaoGravaTextoClaro(t *testing.T) {
	db := setupEstoque(t)
	s := "cpf-123"
	e := &estoqueTeste{SKU: "x", Segredo: &s}
	if err := Create(db, e); err != nil {
		t.Fatal(err)
	}
	var raw sql.NullString
	if err := db.QueryRow("SELECT segredo FROM estoque_testes WHERE id = ?", e.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw.String, "$enc$") || strings.Contains(raw.String, "cpf") {
		t.Errorf("campo *string com encrypt gravado em texto claro: %q", raw.String)
	}
	got, _ := FromDB[estoqueTeste](db).WhereEq("id", e.ID).First()
	if got.Segredo == nil || *got.Segredo != s {
		t.Errorf("leitura deveria decifrar: %v", got.Segredo)
	}
	// nil continua nulo
	e2 := &estoqueTeste{SKU: "y"}
	if err := Create(db, e2); err != nil {
		t.Fatal(err)
	}
	got2, _ := FromDB[estoqueTeste](db).WhereEq("id", e2.ID).First()
	if got2.Segredo != nil {
		t.Error("ponteiro nil deveria continuar nil")
	}
}

type encInt struct {
	ID  int64 `kyrux:"pk"`
	Num int   `kyrux:"encrypt"`
}

func TestEncryptEmTipoNaoSuportadoDaPanic(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("encrypt num int deveria dar panic no buildMeta")
		}
	}()
	metaOf[encInt]()
}

func TestWithCarregaRelacoes(t *testing.T) {
	db := openFileDB(t)
	if err := EnsureSQLiteTable[autorTeste](db); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSQLiteTable[postTeste](db); err != nil {
		t.Fatal(err)
	}
	a1, a2 := &autorTeste{Nome: "Ana"}, &autorTeste{Nome: "Bia"}
	Create(db, a1)
	Create(db, a2)
	for _, p := range []*postTeste{{Titulo: "p1", AutorID: a1.ID}, {Titulo: "p2", AutorID: a1.ID}, {Titulo: "p3", AutorID: a2.ID}} {
		if err := Create(db, p); err != nil {
			t.Fatal(err)
		}
	}

	autores, err := FromDB[autorTeste](db).With("Posts").OrderBy("id").All()
	if err != nil {
		t.Fatal(err)
	}
	if len(autores[0].Posts) != 2 || len(autores[1].Posts) != 1 {
		t.Errorf("has-many: %d e %d posts", len(autores[0].Posts), len(autores[1].Posts))
	}

	posts, err := FromDB[postTeste](db).With("Autor").OrderBy("id").All()
	if err != nil {
		t.Fatal(err)
	}
	if posts[0].Autor == nil || posts[0].Autor.Nome != "Ana" || posts[2].Autor.Nome != "Bia" {
		t.Errorf("belongs-to não carregou: %+v", posts[0].Autor)
	}

	if _, err := FromDB[postTeste](db).With("Inexistente").All(); err == nil {
		t.Error("With de relação inexistente deveria dar erro")
	}
}

func TestPrefetchDivideEmBlocos(t *testing.T) {
	db := openFileDB(t)
	if err := EnsureSQLiteTable[postTeste](db); err != nil {
		t.Fatal(err)
	}
	if err := Create(db, &postTeste{Titulo: "x", AutorID: 7}); err != nil {
		t.Fatal(err)
	}
	keys := make([]int64, 12000) // acima do antigo limite de 5000
	for i := range keys {
		keys[i] = int64(i)
	}
	got, err := Prefetch[postTeste](db, "autor_id", keys, func(p *postTeste) int64 { return p.AutorID })
	if err != nil {
		t.Fatalf("prefetch com 12000 chaves: %v", err)
	}
	if len(got[7]) != 1 {
		t.Errorf("esperava 1 post do autor 7: %v", got)
	}
}

func TestCtxCanceladoAbortaQuery(t *testing.T) {
	db := setupEstoque(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FromDB[estoqueTeste](db).Ctx(ctx).All(); err == nil {
		t.Error("query com context cancelado deveria falhar")
	}
}

func TestTransactionContextUsaCacheEPropagaCtx(t *testing.T) {
	db := setupEstoque(t)
	err := db.TransactionContext(context.Background(), func(tx *database.Tx) error {
		if err := CreateTx(tx, &estoqueTeste{SKU: "tx"}); err != nil {
			return err
		}
		_, err := FromTx[estoqueTeste](tx).WhereEq("sku", "tx").First()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDBQueryTimeout(t *testing.T) {
	database.SetQueryTimeout(time.Nanosecond)
	defer database.SetQueryTimeout(0)
	db := setupEstoque(t)
	time.Sleep(time.Millisecond)
	if _, err := FromDB[estoqueTeste](db).All(); err == nil {
		t.Error("com prazo de 1ns a query deveria estourar o prazo")
	}
}
