package orm

import (
	"context"
	"database/sql"
	"time"

	"kyrux/core/database"
)

// sqlExec é satisfeito por *database.DB e *database.Tx — permite que o mesmo
// builder execute dentro e fora de transações, sempre com context.
type sqlExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// stmtFor devolve o prepared statement em cache para sqlStr — da conexão
// (*database.DB) ou ligado à transação (*database.Tx, via tx.Stmt sobre o
// statement em cache da conexão de origem). release devolve a referência ao
// cache; nil quando não há cache (a query roda direto).
func stmtFor(ctx context.Context, exec sqlExec, sqlStr string) (*sql.Stmt, func()) {
	switch e := exec.(type) {
	case *database.DB:
		if s, release, err := e.AcquireStmt(ctx, sqlStr); err == nil {
			return s, release
		}
	case *database.Tx:
		if s, release, err := e.StmtCached(ctx, sqlStr); err == nil {
			return s, release
		}
	}
	return nil, nil
}

// defaultCtx é o context usado quando o builder não recebeu um (Ctx): o da
// transação, se houver, ou Background.
func defaultCtx(exec sqlExec) context.Context {
	if tx, ok := exec.(*database.Tx); ok && tx.Ctx != nil {
		return tx.Ctx
	}
	return context.Background()
}

// execSQL executa uma escrita com prazo padrão (DB_QUERY_TIMEOUT), cache de
// statements e registro para observabilidade.
func execSQL(ctx context.Context, exec sqlExec, sqlStr string, args []any) (sql.Result, error) {
	if ctx == nil {
		ctx = defaultCtx(exec)
	}
	ctx, cancel := database.QueryContext(ctx)
	defer cancel()
	start := time.Now()
	var (
		res sql.Result
		err error
	)
	if stmt, release := stmtFor(ctx, exec, sqlStr); stmt != nil {
		res, err = stmt.ExecContext(ctx, args...)
		release()
	} else {
		res, err = exec.ExecContext(ctx, sqlStr, args...)
	}
	database.Observe(ctx, sqlStr, time.Since(start), err)
	return res, err
}

// queryRows executa uma leitura e devolve as linhas mais a função done, que
// fecha as linhas, devolve o statement ao cache e cancela o prazo — chame
// done (com defer) depois de ler tudo.
func queryRows(ctx context.Context, exec sqlExec, sqlStr string, args []any) (*sql.Rows, func(), error) {
	if ctx == nil {
		ctx = defaultCtx(exec)
	}
	ctx, cancel := database.QueryContext(ctx)
	start := time.Now()
	var (
		rows    *sql.Rows
		err     error
		release func()
	)
	if stmt, rel := stmtFor(ctx, exec, sqlStr); stmt != nil {
		rows, err = stmt.QueryContext(ctx, args...)
		release = rel
	} else {
		rows, err = exec.QueryContext(ctx, sqlStr, args...)
	}
	database.Observe(ctx, sqlStr, time.Since(start), err)
	if err != nil {
		if release != nil {
			release()
		}
		cancel()
		return nil, nil, err
	}
	done := func() {
		rows.Close()
		if release != nil {
			release()
		}
		cancel()
	}
	return rows, done, nil
}

// scanRow executa a query e escaneia a única linha esperada em dest.
// Devolve sql.ErrNoRows quando não há linha.
func scanRow(ctx context.Context, exec sqlExec, sqlStr string, args []any, dest ...any) error {
	rows, done, err := queryRows(ctx, exec, sqlStr, args)
	if err != nil {
		return err
	}
	defer done()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	return rows.Close()
}
