package cli

import (
	"database/sql"
	"fmt"
	"kyrux/core/database"
	"kyrux/core/environment"
	"kyrux/core/security/crypton"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ── rotatekeys ────────────────────────────────────────────────────────────────
//
// Fluxo de rotação da chave de cifra de campos:
//
//  1. coloque a chave nova no início de FIELD_ENCRYPTION_KEYS
//     (ex.: "2:chave-nova,1:chave-antiga" — a primeira é a atual);
//  2. faça o deploy: leituras usam o id gravado no valor, escritas novas já
//     saem com a chave 2;
//  3. rode "go run main.go rotatekeys" para recifrar o que ainda está na 1;
//  4. só então remova "1:..." do .env.

var reIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// modelFiles lista os arquivos Go com models: apps/*/models, auth e admin.
func modelFiles() ([]string, error) {
	var files []string
	for _, pattern := range []string{
		filepath.Join("apps", "*", "models", "*.go"),
		filepath.Join("core", "security", "auth", "*.go"),
		filepath.Join("core", "admin", "*.go"),
	} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("listar %s: %w", pattern, err)
		}
		files = append(files, m...)
	}
	return excludeTestFiles(files), nil
}

func runRotateKeys(dryRun bool) error {
	_ = environment.Load(".env")

	if environment.GetOr("DB_ENABLED", "false") != "true" {
		return fmt.Errorf("DB_ENABLED=false — banco de dados não configurado")
	}
	driver := environment.GetOr("DB_DRIVER", "postgres")
	dsn := environment.Get("DB_DSN")
	if dsn == "" {
		return fmt.Errorf("DB_DSN não configurado no .env")
	}

	crypton.SetEncryptionKey(environment.Get("FIELD_ENCRYPTION_KEY"))
	if spec := environment.Get("FIELD_ENCRYPTION_KEYS"); spec != "" {
		if err := crypton.SetEncryptionKeys(spec); err != nil {
			return err
		}
	}
	if !crypton.HasEncryptionKey() {
		return fmt.Errorf("nenhuma chave em FIELD_ENCRYPTION_KEYS / FIELD_ENCRYPTION_KEY")
	}

	files, err := modelFiles()
	if err != nil {
		return err
	}

	db, err := database.Open(driver, dsn)
	if err != nil {
		return fmt.Errorf("conectar ao banco: %w", err)
	}
	defer db.Close()

	fmt.Printf("Chave atual: %s", crypton.CurrentEncryptionKeyID())
	if dryRun {
		fmt.Print(" (dry-run — nada será gravado)")
	}
	fmt.Println()

	total, tables := 0, 0
	for _, f := range files {
		models, err := migParseFile(f)
		if err != nil {
			fmt.Printf("  aviso: ignorando %s: %v\n", f, err)
			continue
		}
		for _, m := range models {
			var cols []string
			for _, fd := range m.Fields {
				if fd.Encrypt {
					cols = append(cols, fd.Column)
				}
			}
			if len(cols) == 0 {
				continue
			}
			tables++
			n, err := rotateTable(db, m.Table, migPKColumn(m), cols, dryRun)
			if err != nil {
				return fmt.Errorf("%s: %w", m.Table, err)
			}
			fmt.Printf("  %s (%s): %d linha(s)\n", m.Table, strings.Join(cols, ", "), n)
			total += n
		}
	}

	if tables == 0 {
		fmt.Println("Nenhum model com kyrux:\"encrypt\".")
		return nil
	}
	verb := "recifradas"
	if dryRun {
		verb = "a recifrar"
	}
	fmt.Printf("Total: %d linha(s) %s.\n", total, verb)
	return nil
}

// rotateTable recifra, com a chave atual, as colunas cols de table que ainda
// usam outra chave. Lê tudo antes de gravar (o SQLite não aceita UPDATE com o
// cursor aberto na mesma conexão) e grava numa transação por tabela.
// Devolve quantas linhas precisavam de mudança.
func rotateTable(db *database.DB, table, pk string, cols []string, dryRun bool) (int, error) {
	for _, id := range append([]string{table, pk}, cols...) {
		if !reIdent.MatchString(id) {
			return 0, fmt.Errorf("nome inválido: %q", id)
		}
	}
	q := func(id string) string { return rotQuote(db.Driver, id) }

	sel := make([]string, len(cols))
	for i, c := range cols {
		sel[i] = q(c)
	}
	rows, err := db.Query("SELECT " + q(pk) + ", " + strings.Join(sel, ", ") + " FROM " + q(table))
	if err != nil {
		return 0, err
	}

	type change struct {
		pk   any
		vals []sql.NullString
		dirt []bool
	}
	var changes []change
	for rows.Next() {
		var pkv any
		vals := make([]sql.NullString, len(cols))
		dest := []any{&pkv}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return 0, err
		}
		if b, ok := pkv.([]byte); ok {
			pkv = string(b) // MySQL devolve []byte; o buffer é reaproveitado
		}
		ch := change{pk: pkv, vals: vals, dirt: make([]bool, len(cols))}
		any := false
		for i, v := range vals {
			if !v.Valid || !crypton.NeedsReencrypt(v.String) {
				continue
			}
			nv, err := crypton.Reencrypt(v.String)
			if err != nil {
				rows.Close()
				return 0, fmt.Errorf("%s=%v coluna %s: %w", pk, pkv, cols[i], err)
			}
			ch.vals[i].String = nv
			ch.dirt[i] = true
			any = true
		}
		if any {
			changes = append(changes, ch)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	if dryRun || len(changes) == 0 {
		return len(changes), nil
	}

	err = db.Transaction(func(tx *database.Tx) error {
		for _, ch := range changes {
			var sets []string
			var args []any
			for i, c := range cols {
				if ch.dirt[i] {
					args = append(args, ch.vals[i].String)
					sets = append(sets, q(c)+" = "+rotPlaceholder(db.Driver, len(args)))
				}
			}
			args = append(args, ch.pk)
			stmt := "UPDATE " + q(table) + " SET " + strings.Join(sets, ", ") +
				" WHERE " + q(pk) + " = " + rotPlaceholder(db.Driver, len(args))
			if _, err := tx.Exec(stmt, args...); err != nil {
				return err
			}
		}
		return nil
	})
	return len(changes), err
}

func rotQuote(driver, id string) string {
	switch driver {
	case "postgres", "pgx", "pgx/v5":
		return `"` + id + `"`
	case "mysql":
		return "`" + id + "`"
	case "sqlserver", "mssql":
		return "[" + id + "]"
	}
	return id
}

func rotPlaceholder(driver string, n int) string {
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
