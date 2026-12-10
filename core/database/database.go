package database

import (
	"container/list"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"kyrux/core/environment"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const maxCachedStmts = 512

// stmtCache é um cache LRU de prepared statements com contagem de
// referências: o statement expulso pelo LRU só é fechado quando a última
// goroutine que o pegou devolve (release). Sem a contagem, fechar no momento
// da expulsão derrubava uma query em andamento em outra goroutine com
// "sql: statement is closed".
type stmtCache struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List // frente = usado mais recentemente
}

type stmtEntry struct {
	key     string
	stmt    *sql.Stmt
	refs    int  // goroutines usando o statement agora
	evicted bool // saiu do cache; fecha quando refs chegar a zero
}

func newStmtCache() *stmtCache {
	return &stmtCache{items: make(map[string]*list.Element), order: list.New()}
}

// acquire devolve o statement em cache (com uma referência a mais) ou nil.
func (c *stmtCache) acquire(key string) (*stmtEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		e := el.Value.(*stmtEntry)
		e.refs++
		return e, true
	}
	return nil, false
}

// put guarda s (já com uma referência para o chamador). Se outra goroutine
// cacheou a mesma query antes, devolve a entrada existente e s é fechado.
func (c *stmtCache) put(key string, s *sql.Stmt) *stmtEntry {
	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		e := el.Value.(*stmtEntry)
		e.refs++
		c.mu.Unlock()
		_ = s.Close()
		return e
	}
	e := &stmtEntry{key: key, stmt: s, refs: 1}
	c.items[key] = c.order.PushFront(e)
	var toClose *sql.Stmt
	if c.order.Len() > maxCachedStmts {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		old := oldest.Value.(*stmtEntry)
		delete(c.items, old.key)
		old.evicted = true
		if old.refs == 0 {
			toClose = old.stmt
		}
	}
	c.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
	return e
}

// release devolve a referência; fecha o statement expulso sem usuários.
func (c *stmtCache) release(e *stmtEntry) {
	c.mu.Lock()
	e.refs--
	closeNow := e.evicted && e.refs == 0
	c.mu.Unlock()
	if closeNow {
		_ = e.stmt.Close()
	}
}

func (c *stmtCache) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, el := range c.items {
		if s := el.Value.(*stmtEntry).stmt; s != nil {
			_ = s.Close()
		}
	}
	c.items = make(map[string]*list.Element)
	c.order.Init()
}

// DB encapsula *sql.DB com o nome do driver e um schema opcional.
type DB struct {
	*sql.DB
	Driver string
	Schema string
	// Read é a réplica de leitura (DB_READ_DSN), ou nil. O ORM manda as
	// leituras fora de transação para ela; escritas e transações vão sempre
	// para o primário.
	Read  *DB
	stmts *stmtCache
}

// reSchema aceita só identificadores simples: o schema entra no SQL como
// nome (não dá para usar placeholder), então nada além de letras, dígitos e
// "_" pode chegar lá.
var reSchema = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

// ValidSchema reporta se name pode ser usado como schema — use para validar
// um tenant vindo de subdomínio ou header antes de WithSchema.
func ValidSchema(name string) bool { return reSchema.MatchString(name) }

// ErrInvalidSchema é devolvido pelo ORM quando DB.Schema não é um
// identificador válido (ver ValidSchema).
var ErrInvalidSchema = errors.New("database: nome de schema inválido")

// WithSchema retorna uma cópia de DB com o schema definido — útil para multi-tenant.
// O cache de statements é compartilhado: pertence à conexão, não ao schema.
// O nome é validado (ver ValidSchema): um nome inválido causa panic, porque
// ele entraria no SQL sem placeholder. Se o schema vier da requisição,
// valide antes com ValidSchema e responda 404/400 ao visitante.
//
//	db := fw.DB.Use().WithSchema("tenant_abc")
func (db *DB) WithSchema(schema string) *DB {
	if schema != "" && !ValidSchema(schema) {
		panic(fmt.Sprintf("database: WithSchema: nome de schema inválido: %q", schema))
	}
	cp := &DB{DB: db.DB, Driver: db.Driver, Schema: schema, stmts: db.stmts}
	if db.Read != nil {
		cp.Read = &DB{DB: db.Read.DB, Driver: db.Read.Driver, Schema: schema, stmts: db.Read.stmts}
	}
	return cp
}

// Tx embrulha *sql.Tx com o driver e o schema da conexão de origem,
// permitindo usar o ORM dentro da transação (orm.FromTx / orm.CreateTx).
// Os métodos de *sql.Tx (Exec, Query, QueryRow...) continuam disponíveis.
type Tx struct {
	*sql.Tx
	Driver string
	Schema string
	// Ctx é o context da transação (TransactionContext); o ORM o usa como
	// padrão nas queries feitas com FromTx/CreateTx.
	Ctx context.Context
	db  *DB
}

// Transaction executa fn dentro de uma transação: commit se fn devolver nil,
// rollback caso contrário — inclusive em panic (que é re-propagado).
//
//	err := fw.DB.Use().Transaction(func(tx *database.Tx) error {
//	    if err := orm.CreateTx(tx, &pedido); err != nil { return err }
//	    return orm.FromTx[Saldo](tx).Where("id = ?", 1).Update(map[string]any{"valor": novo})
//	})
func (db *DB) Transaction(fn func(tx *Tx) error) error {
	return db.TransactionContext(context.Background(), fn)
}

// TransactionContext é Transaction com context: cancelar ctx (ex: o cliente
// fechou a conexão) desfaz a transação, e as queries do ORM dentro dela
// herdam ctx.
func (db *DB) TransactionContext(ctx context.Context, fn func(tx *Tx) error) error {
	sqlTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			sqlTx.Rollback()
			panic(r)
		}
	}()
	if err := fn(&Tx{Tx: sqlTx, Driver: db.Driver, Schema: db.Schema, Ctx: ctx, db: db}); err != nil {
		sqlTx.Rollback()
		return err
	}
	return sqlTx.Commit()
}

// StmtCached devolve o statement em cache da conexão de origem ligado a esta
// transação (tx.Stmt), mais a função que libera a referência no cache —
// chame-a depois de terminar de usar o statement (inclusive de ler as linhas).
func (tx *Tx) StmtCached(ctx context.Context, query string) (*sql.Stmt, func(), error) {
	if tx.db == nil || tx.db.stmts == nil {
		return nil, nil, errNoCache
	}
	s, release, err := tx.db.AcquireStmt(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	return tx.Tx.StmtContext(ctx, s), release, nil
}

var errNoCache = errors.New("database: sem cache de statements")

// Manager gerencia múltiplas conexões SQL nomeadas.
type Manager struct {
	mu    sync.RWMutex
	conns map[string]*DB
	order []string
}

func NewManager() *Manager {
	return &Manager{conns: make(map[string]*DB)}
}

// AddDB registra uma conexão já aberta no Manager sem reabri-la.
// Útil quando a conexão foi criada externamente (ex: orm.LoadDatabases).
func (m *Manager) AddDB(name string, db *DB) {
	m.mu.Lock()
	if _, exists := m.conns[name]; !exists {
		m.order = append(m.order, name)
	}
	m.conns[name] = db
	m.mu.Unlock()
}

// Add abre e registra uma conexão nomeada.
// Use "default" como name para a conexão principal.
func (m *Manager) Add(name, driver, dsn string) error {
	db, err := open(driver, dsn)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if _, exists := m.conns[name]; !exists {
		m.order = append(m.order, name)
	}
	m.conns[name] = db
	m.mu.Unlock()
	return nil
}

// ConnInfo descreve uma conexão registrada no Manager.
type ConnInfo struct {
	Name   string
	Driver string
	Status string // "online" | "offline"
}

// Info retorna o status de todas as conexões registradas na ordem de inserção.
func (m *Manager) Info() []ConnInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]ConnInfo, 0, len(m.order))
	for _, name := range m.order {
		db := m.conns[name]
		status := "online"
		if err := db.PingContext(ctx); err != nil {
			status = "offline"
		}
		result = append(result, ConnInfo{Name: name, Driver: db.Driver, Status: status})
	}
	return result
}

// Use retorna a conexão pelo nome. Sem argumento retorna a conexão "default";
// se não houver uma conexão chamada "default", retorna a primeira registrada.
func (m *Manager) Use(name ...string) *DB {
	key := "default"
	if len(name) > 0 && name[0] != "" {
		key = name[0]
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if db, ok := m.conns[key]; ok {
		return db
	}
	if len(m.order) > 0 {
		return m.conns[m.order[0]]
	}
	return nil
}

// Close encerra todas as conexões registradas.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, db := range m.conns {
		db.Close()
	}
}

// Open abre uma conexão direta sem registrá-la no Manager.
// Indicado para ferramentas CLI que não precisam do Manager completo.
func Open(driver, dsn string) (*DB, error) {
	return open(driver, dsn)
}

func open(driver, dsn string) (*DB, error) {
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("database: open [%s]: %w", driver, err)
	}
	// Configuráveis via env vars (se presentes) — fallback para valores sensatos.
	maxOpen := 25
	if v := environment.Get("DB_MAX_OPEN_CONNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxOpen = n
		}
	}
	maxIdle := 5
	if v := environment.Get("DB_MAX_IDLE_CONNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			maxIdle = n
		}
	}
	maxLifetime := 30 * time.Minute
	if v := environment.Get("DB_CONN_MAX_LIFETIME_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxLifetime = time.Duration(n) * time.Second
		}
	}
	maxIdleTime := 5 * time.Minute
	if v := environment.Get("DB_CONN_MAX_IDLE_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			maxIdleTime = time.Duration(n) * time.Second
		}
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(maxLifetime)
	db.SetConnMaxIdleTime(maxIdleTime)
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("database: ping [%s]: %w", driver, err)
	}
	return &DB{DB: db, Driver: driver, stmts: newStmtCache()}, nil
}

// AcquireStmt prepara (se necessário) e devolve um *sql.Stmt do cache LRU,
// junto com a função que devolve a referência — chame release depois de
// terminar de usar o statement, inclusive de ler as linhas. Um statement
// expulso do cache só é fechado quando ninguém mais o usa.
func (db *DB) AcquireStmt(ctx context.Context, query string) (*sql.Stmt, func(), error) {
	if db.stmts == nil {
		s, err := db.DB.PrepareContext(ctx, query)
		if err != nil {
			return nil, nil, err
		}
		return s, func() { _ = s.Close() }, nil
	}
	if e, ok := db.stmts.acquire(query); ok {
		return e.stmt, func() { db.stmts.release(e) }, nil
	}
	s, err := db.DB.PrepareContext(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	e := db.stmts.put(query, s)
	return e.stmt, func() { db.stmts.release(e) }, nil
}

// PrepareCached é mantido por compatibilidade: devolve o statement em cache
// sem segurar referência. Prefira AcquireStmt, que protege contra o
// fechamento do statement por expulsão do LRU enquanto ele está em uso.
func (db *DB) PrepareCached(query string) (*sql.Stmt, error) {
	s, release, err := db.AcquireStmt(context.Background(), query)
	if err != nil {
		return nil, err
	}
	release()
	return s, nil
}

// Close fecha statements em cache e a conexão subjacente.
func (db *DB) Close() error {
	if db == nil || db.DB == nil {
		return nil
	}
	if db.stmts != nil {
		db.stmts.closeAll()
	}
	if db.Read != nil && db.Read.DB != db.DB {
		_ = db.Read.Close()
	}
	return db.DB.Close()
}
