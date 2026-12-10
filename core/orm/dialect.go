package orm

import (
	"errors"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	"modernc.org/sqlite"
)

// dialect concentra o que muda de um banco para outro no SQL gerado pelo
// ORM: formato do placeholder, LIMIT/OFFSET, retorno da PK no INSERT, aspas
// em nomes e limite de parâmetros por query.
type dialect int

const (
	dialectGeneric dialect = iota
	dialectPostgres
	dialectMySQL
	dialectSQLite
	dialectSQLServer
	dialectOracle
)

func dialectOf(driver string) dialect {
	switch driver {
	case "postgres", "pgx", "pgx/v5":
		return dialectPostgres
	case "mysql":
		return dialectMySQL
	case "sqlite", "sqlite3":
		return dialectSQLite
	case "sqlserver", "mssql":
		return dialectSQLServer
	case "oracle", "godror", "oci8":
		return dialectOracle
	}
	return dialectGeneric
}

// isPG reporta se o driver é PostgreSQL (lib/pq ou pgx).
func isPG(driver string) bool { return dialectOf(driver) == dialectPostgres }

// placeholder devolve o n-ésimo placeholder (1-based) no formato do banco.
func (d dialect) placeholder(n int) string {
	switch d {
	case dialectPostgres:
		return "$" + strconv.Itoa(n)
	case dialectSQLServer:
		return "@p" + strconv.Itoa(n)
	case dialectOracle:
		return ":" + strconv.Itoa(n)
	}
	return "?"
}

// nativeQuestion reporta se o driver já usa "?" como placeholder.
func (d dialect) nativeQuestion() bool {
	return d == dialectMySQL || d == dialectSQLite || d == dialectGeneric
}

// maxParams é o máximo de parâmetros por query aceito pelo banco (com folga).
func (d dialect) maxParams() int {
	switch d {
	case dialectSQLServer:
		return 2000 // limite real: 2100
	case dialectSQLite:
		return 32000 // limite real (SQLite >= 3.32): 32766
	}
	return 65000 // PostgreSQL/MySQL: 65535
}

// maxInList é o máximo de itens numa única lista IN (...). O Oracle recusa
// mais de 1000 (ORA-01795); WhereIn quebra listas maiores em vários IN
// ligados por OR.
func (d dialect) maxInList() int {
	switch d {
	case dialectOracle:
		return 1000
	case dialectSQLServer:
		return 2000
	}
	return maxWhereInSize
}

// quoteIdent põe um nome (já validado) entre aspas, preservando a regra de
// maiúsculas que o banco aplicaria ao nome sem aspas: PostgreSQL guarda em
// minúsculas e Oracle em maiúsculas — assim WithSchema("Tenant") continua
// apontando para o mesmo schema de antes.
func (d dialect) quoteIdent(name string) string {
	switch d {
	case dialectPostgres:
		return `"` + strings.ToLower(name) + `"`
	case dialectOracle:
		return `"` + strings.ToUpper(name) + `"`
	case dialectMySQL:
		return "`" + name + "`"
	case dialectSQLServer:
		return "[" + name + "]"
	}
	return `"` + name + `"`
}

// writeLimit acrescenta LIMIT/OFFSET (ou o equivalente) e devolve os args
// com os valores na ordem em que os placeholders aparecem. hasOrder diz se a
// query já tem ORDER BY (o SQL Server exige um para usar OFFSET/FETCH).
//
// off < 0 força o OFFSET com valor 0 (usado pela paginação, para o SQL ser
// o mesmo em todas as páginas e o statement em cache ser reaproveitado).
func (d dialect) writeLimit(sb *strings.Builder, hasOrder bool, lim, off int, args []any) []any {
	always := off < 0
	off = max(off, 0)
	if lim <= 0 && off <= 0 && !always {
		return args
	}
	switch d {
	case dialectSQLServer:
		if !hasOrder {
			sb.WriteString(" ORDER BY (SELECT NULL)")
		}
		sb.WriteString(" OFFSET ? ROWS")
		args = append(args, max(off, 0))
		if lim > 0 {
			sb.WriteString(" FETCH NEXT ? ROWS ONLY")
			args = append(args, lim)
		}
	case dialectOracle:
		if off > 0 || always {
			sb.WriteString(" OFFSET ? ROWS")
			args = append(args, off)
		}
		if lim > 0 {
			sb.WriteString(" FETCH NEXT ? ROWS ONLY")
			args = append(args, lim)
		}
	default:
		if lim > 0 {
			sb.WriteString(" LIMIT ?")
			args = append(args, lim)
		} else {
			// OFFSET sem LIMIT: MySQL e SQLite exigem um LIMIT antes.
			switch d {
			case dialectMySQL:
				sb.WriteString(" LIMIT 18446744073709551615")
			case dialectSQLite:
				sb.WriteString(" LIMIT -1")
			}
		}
		if off > 0 || always {
			sb.WriteString(" OFFSET ?")
			args = append(args, off)
		}
	}
	return args
}

// rewritePlaceholders converte os "?" da query para o formato do driver
// ($N no PostgreSQL, @pN no SQL Server, :N no Oracle). Um pequeno lexer pula
// literais ('...'), identificadores entre aspas ("...", `...`, [...]) e
// comentários, então um "?" dentro deles não vira placeholder. "??" é o
// escape para um "?" literal — necessário para os operadores JSONB do
// PostgreSQL (?, ?|, ?&): Where("dados ?? ?", "chave").
func rewritePlaceholders(driver, query string) string {
	d := dialectOf(driver)
	if d.nativeQuestion() && !strings.Contains(query, "??") {
		return query // caminho rápido: nada a converter
	}
	if strings.IndexByte(query, '?') < 0 {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	n := 1
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch c {
		case '\'', '"', '`':
			j := skipQuoted(query, i, c)
			b.WriteString(query[i:j])
			i = j - 1
		case '[':
			if d == dialectSQLServer {
				j := skipQuoted(query, i, ']')
				b.WriteString(query[i:j])
				i = j - 1
			} else {
				b.WriteByte(c)
			}
		case '-':
			if i+1 < len(query) && query[i+1] == '-' {
				j := strings.IndexByte(query[i:], '\n')
				if j < 0 {
					j = len(query) - i
				}
				b.WriteString(query[i : i+j])
				i += j - 1
			} else {
				b.WriteByte(c)
			}
		case '/':
			if i+1 < len(query) && query[i+1] == '*' {
				j := strings.Index(query[i+2:], "*/")
				end := len(query)
				if j >= 0 {
					end = i + 2 + j + 2
				}
				b.WriteString(query[i:end])
				i = end - 1
			} else {
				b.WriteByte(c)
			}
		case '?':
			if i+1 < len(query) && query[i+1] == '?' {
				b.WriteByte('?')
				i++
				continue
			}
			if d.nativeQuestion() {
				b.WriteByte('?')
			} else {
				b.WriteString(d.placeholder(n))
			}
			n++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// skipQuoted devolve o índice logo após o fechamento do trecho que começa em
// query[start] (o caractere de abertura). Aspas dobradas (” ou "") contam
// como escape. Sem fechamento, vai até o fim.
func skipQuoted(query string, start int, closing byte) int {
	for i := start + 1; i < len(query); i++ {
		if query[i] == closing {
			if closing != ']' && i+1 < len(query) && query[i+1] == closing {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(query)
}

// isUniqueViolation reporta se err veio de uma constraint UNIQUE (ou PK)
// violada — usado por GetOrCreate/UpdateOrCreate para distinguir "outro
// processo criou a linha entre o SELECT e o INSERT" (corrida esperada, trata
// como sucesso) de qualquer outro erro de banco (propaga).
//
// Os drivers embutidos (lib/pq, MySQL, SQLite) são checados pelo tipo de
// erro. Os demais, que o framework não importa, são reconhecidos pelos
// métodos que expõem o código do erro:
//   - pgx (*pgconn.PgError): SQLState() == "23505";
//   - SQL Server (go-mssqldb): SQLErrorNumber() 2627 (PK/UNIQUE) ou 2601 (índice único);
//   - Oracle (go-ora, godror): código ORA-00001.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == "23505" // unique_violation (SQLSTATE)
	}
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		return myErr.Number == 1062 // ER_DUP_ENTRY
	}
	var liteErr *sqlite.Error
	if errors.As(err, &liteErr) {
		return strings.Contains(liteErr.Error(), "UNIQUE constraint")
	}
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState() == "23505"
	}
	var mssql interface{ SQLErrorNumber() int32 }
	if errors.As(err, &mssql) {
		n := mssql.SQLErrorNumber()
		return n == 2627 || n == 2601
	}
	var oraCode interface{ Code() int }
	if errors.As(err, &oraCode) && oraCode.Code() == 1 {
		return true
	}
	// go-ora (*network.OracleError) só expõe o código no campo ErrCode e na
	// mensagem, que sempre começa com o código ORA-NNNNN (padrão estável do
	// Oracle, não um texto traduzível).
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.HasPrefix(e.Error(), "ORA-00001") {
			return true
		}
	}
	return false
}
