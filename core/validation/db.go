package validation

import (
	"context"
	"database/sql"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"kyrux/core/database"
)

// As regras unique e exists consultam o banco configurado com SetDB (o
// bootstrap aponta para o banco padrão, fw.DB.Use()).
//
//	unique:tabela,coluna               — nenhuma linha com esse valor
//	unique:tabela,coluna,ID            — ignora a linha cuja PK é o valor do
//	                                     campo ID (edição do próprio registro)
//	unique:tabela,coluna,ID,uuid       — idem, com a PK na coluna uuid
//	exists:tabela,coluna               — o valor existe na tabela
//
// O terceiro parâmetro de unique é o nome de outro campo (Struct) ou um
// valor literal (Map). Sem banco configurado, as duas regras falham — nunca
// aprovam um valor sem verificar.

var dbSource atomic.Pointer[func() *database.DB]

// SetDB define de onde unique/exists leem.
func SetDB(fn func() *database.DB) { dbSource.Store(&fn) }

var reIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

func currentDB() *database.DB {
	p := dbSource.Load()
	if p == nil {
		return nil
	}
	return (*p)()
}

func placeholder(driver string, n int) string {
	switch driver {
	case "postgres", "pgx", "pgx/v5":
		return "$" + strconv.Itoa(n)
	case "sqlserver", "mssql":
		return "@p" + strconv.Itoa(n)
	case "oracle", "godror", "oci8":
		return ":" + strconv.Itoa(n)
	}
	return "?"
}

// countRows conta as linhas de table com col = value (e pk <> except, se dado).
func countRows(table, col string, value any, pkCol string, except any) (int, bool) {
	db := currentDB()
	if db == nil || !reIdent.MatchString(table) || !reIdent.MatchString(col) {
		return 0, false
	}
	q := "SELECT COUNT(*) FROM " + table + " WHERE " + col + " = " + placeholder(db.Driver, 1)
	args := []any{value}
	if except != nil {
		if !reIdent.MatchString(pkCol) {
			return 0, false
		}
		q += " AND " + pkCol + " <> " + placeholder(db.Driver, 2)
		args = append(args, except)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n int
	if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil && err != sql.ErrNoRows {
		return 0, false
	}
	return n, true
}

func uniqueRule(f Field) bool {
	if len(f.Params) < 2 {
		return false
	}
	var except any
	pkCol := "id"
	if len(f.Params) >= 3 && f.Params[2] != "" {
		ref := f.Params[2]
		if v, ok := f.Data[ref]; ok {
			except = deref(v)
		} else {
			except = ref
		}
		if isEmpty(except) || isZeroNumber(except) {
			except = nil // registro novo: nada a ignorar
		}
	}
	if len(f.Params) >= 4 {
		pkCol = strings.TrimSpace(f.Params[3])
	}
	n, ok := countRows(f.Params[0], f.Params[1], f.Value, pkCol, except)
	return ok && n == 0
}

func existsRule(f Field) bool {
	if len(f.Params) < 1 {
		return false
	}
	col := f.Name
	if len(f.Params) >= 2 {
		col = f.Params[1]
	}
	n, ok := countRows(f.Params[0], col, f.Value, "", nil)
	return ok && n > 0
}

func isZeroNumber(v any) bool {
	n, ok := toFloat(v)
	_, isStr := v.(string)
	return ok && !isStr && n == 0
}
