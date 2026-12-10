package orm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"kyrux/core/database"
	"kyrux/core/security/crypton"
	"reflect"
	"strings"
)

// bulkChunkSize limita linhas por INSERT no CreateAll; o limite efetivo
// também respeita o máximo de parâmetros do banco (ver dialect.maxParams).
const bulkChunkSize = 500

// ErrStaleObject é devolvido por Save quando o model tem campo
// kyrux:"version" e a linha foi alterada por outro processo desde a leitura
// (trava otimista): recarregue o registro e refaça a alteração.
var ErrStaleObject = errors.New("orm: registro alterado por outro processo (versão desatualizada)")

// target descreve onde uma escrita roda: conexão ou transação, com context.
type target struct {
	ctx    context.Context
	exec   sqlExec
	driver string
	schema string
}

func dbTarget(ctx context.Context, db *database.DB) target {
	return target{ctx: ctx, exec: db, driver: db.Driver, schema: db.Schema}
}

func txTarget(ctx context.Context, tx *database.Tx) target {
	if ctx == nil {
		ctx = tx.Ctx
	}
	return target{ctx: ctx, exec: tx, driver: tx.Driver, schema: tx.Schema}
}

// Create insere model no banco e preenche o campo PK com o ID gerado.
// Passe sempre um ponteiro para que o PK seja preenchido de volta:
//
//	user := User{Name: "Maria"}
//	err := orm.Create(db, &user)
//	fmt.Println(user.ID) // preenchido
func Create(db *database.DB, model any) error {
	return createInto(dbTarget(nil, db), model)
}

// CreateContext é Create com context (cancelamento e prazo da requisição).
func CreateContext(ctx context.Context, db *database.DB, model any) error {
	return createInto(dbTarget(ctx, db), model)
}

// CreateTx insere model dentro de uma transação (database.Tx) —
// use com fw.DB.Use().Transaction para escrita atômica.
func CreateTx(tx *database.Tx, model any) error {
	return createInto(txTarget(nil, tx), model)
}

// nonPKCols devolve as colunas de INSERT (todas exceto a PK).
func nonPKCols(meta *ModelMeta) []string {
	cols := make([]string, 0, len(meta.Fields))
	for _, f := range meta.Fields {
		if !f.IsPK {
			cols = append(cols, f.Column)
		}
	}
	return cols
}

// rowValues monta placeholders e args de UMA linha de INSERT, aplicando
// default SQL para zero values e hash/encrypt (fail-closed: erro aborta).
func rowValues(meta *ModelMeta, v reflect.Value) (phs []string, args []any, err error) {
	phs = make([]string, 0, len(meta.Fields))
	args = make([]any, 0, len(meta.Fields))
	for _, f := range meta.Fields {
		if f.IsPK {
			continue
		}
		val := v.Field(f.GoIndex).Interface()

		// nanoid: gerado em Go (não dá pra ser um default SQL, precisa do
		// alfabeto do NanoID) — só quando o campo ainda está vazio, pra não
		// sobrescrever um valor que o caller já tenha preenchido na mão.
		// Grava de volta no struct do caller (igual ao PK após o INSERT)
		// pra quem chamou Create já sair com o ID gerado em mãos.
		if f.IsNanoID {
			if s, ok := val.(string); ok && s == "" {
				generated := generateNanoID(f.Size)
				v.Field(f.GoIndex).SetString(generated)
				val = generated
			}
		}

		// Versão da trava otimista começa em 1.
		if f.IsVersion && isZeroValue(val) {
			v.Field(f.GoIndex).SetInt(1)
			val = v.Field(f.GoIndex).Interface()
		}

		// Zero value com default definido (inclui autonow): usa o default SQL.
		if f.Default != "" && isZeroValue(val) {
			phs = append(phs, f.Default)
			continue
		}

		if f.IsHash || f.IsEncrypt {
			val, err = protectValue(f, val, true)
			if err != nil {
				return nil, nil, err
			}
		}

		phs = append(phs, "?")
		args = append(args, val)
	}
	return phs, args, nil
}

// protectValue aplica hash (kyrux:"hash") ou cifra (kyrux:"encrypt") ao
// valor de uma coluna. Aceita string, *string, []byte, sql.NullString e
// crypton.Hashed; qualquer outro tipo é erro — nunca grava texto claro numa
// coluna marcada como sensível. Nulos (ponteiro nil, NullString inválido)
// continuam nulos.
//
// fromStruct diferencia a origem: num Create, um campo string que já é um
// hash Argon2id válido (ex: User.SetPassword) é gravado como está; num
// Update(map) só crypton.Hashed passa sem hash — assim um valor de
// formulário que imite um hash nunca é gravado como hash.
func protectValue(f Field, val any, fromStruct bool) (any, error) {
	var (
		s     string
		isNil bool
	)
	switch x := val.(type) {
	case crypton.Hashed:
		if f.IsHash {
			if !crypton.IsHash(string(x)) {
				return nil, fmt.Errorf("orm: campo %s: crypton.Hashed não é um hash Argon2id válido", f.Column)
			}
			return string(x), nil
		}
		s = string(x)
	case string:
		s = x
	case *string:
		if x == nil {
			isNil = true
		} else {
			s = *x
		}
	case []byte:
		if x == nil {
			isNil = true
		} else {
			s = string(x)
		}
	case sql.NullString:
		if !x.Valid {
			isNil = true
		} else {
			s = x.String
		}
	case nil:
		isNil = true
	default:
		return nil, fmt.Errorf("orm: campo %s: tipo %T não suportado em kyrux:\"hash\"/\"encrypt\" (use string, *string, []byte ou sql.NullString)", f.Column, val)
	}
	if isNil {
		return nil, nil
	}
	if f.IsHash {
		if fromStruct && crypton.IsHash(s) {
			return s, nil
		}
		hashed, err := crypton.HashPassword(s)
		if err != nil {
			return nil, fmt.Errorf("orm: hash campo %s: %w", f.Column, err)
		}
		return hashed, nil
	}
	enc, err := crypton.Encrypt(s)
	if err != nil {
		return nil, fmt.Errorf("orm: encrypt campo %s: %w", f.Column, err)
	}
	return enc, nil
}

// createInto é o núcleo do INSERT — funciona sobre conexão ou transação.
// createInto dispara Creating, insere e dispara Created.
func createInto(t target, model any) error {
	if err := fire(t.ctx, Creating, model); err != nil {
		return hookErr(Creating, err)
	}
	if err := insertOne(t, model); err != nil {
		return err
	}
	if err := fire(t.ctx, Created, model); err != nil {
		return hookErr(Created, err)
	}
	return nil
}

func insertOne(t target, model any) error {
	if err := checkSchema(t.schema); err != nil {
		return err
	}
	rt := reflect.TypeOf(model)
	v := reflect.ValueOf(model)
	if rt.Kind() == reflect.Ptr {
		rt = rt.Elem()
		v = v.Elem()
	}
	meta := cachedMeta(rt)
	d := dialectOf(t.driver)

	cols := nonPKCols(meta)
	phs, args, err := rowValues(meta, v)
	if err != nil {
		return err
	}

	table := qualifiedTable(t.driver, t.schema, meta.Table)
	var pkVal reflect.Value
	if meta.PKField != nil {
		pkVal = v.Field(meta.PKField.GoIndex)
	}

	switch {
	case meta.PKField != nil && (d == dialectPostgres || d == dialectSQLServer):
		// PostgreSQL: RETURNING; SQL Server: OUTPUT INSERTED — a PK volta
		// na mesma ida ao banco.
		var sqlStr string
		if d == dialectPostgres {
			sqlStr = fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) RETURNING %s",
				table, strings.Join(cols, ", "), strings.Join(phs, ", "), meta.PKField.Column)
		} else {
			sqlStr = fmt.Sprintf("INSERT INTO %s (%s) OUTPUT INSERTED.%s VALUES (%s)",
				table, strings.Join(cols, ", "), meta.PKField.Column, strings.Join(phs, ", "))
		}
		var dest any
		if pkVal.CanAddr() {
			dest = pkVal.Addr().Interface()
		} else {
			var discard any
			dest = &discard
		}
		if err := scanRow(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), args, dest); err != nil {
			return fmt.Errorf("orm: create: %w", err)
		}
		return nil

	case meta.PKField != nil && d == dialectOracle && pkVal.CanAddr():
		// Oracle: RETURNING ... INTO com parâmetro de saída.
		sqlStr := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) RETURNING %s INTO ?",
			table, strings.Join(cols, ", "), strings.Join(phs, ", "), meta.PKField.Column)
		args = append(args, sql.Out{Dest: pkVal.Addr().Interface()})
		if _, err := execSQL(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), args); err != nil {
			return fmt.Errorf("orm: create: %w", err)
		}
		return nil
	}

	sqlStr := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		table, strings.Join(cols, ", "), strings.Join(phs, ", "))
	result, err := execSQL(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), args)
	if err != nil {
		return fmt.Errorf("orm: create: %w", err)
	}
	// MySQL / SQLite retornam LastInsertId.
	if meta.PKField != nil {
		if id, err := result.LastInsertId(); err == nil && pkVal.CanSet() {
			switch pkVal.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
				pkVal.SetInt(id)
			case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				pkVal.SetUint(uint64(id))
			}
		}
	}
	return nil
}

// CreateAll insere todos os models em INSERTs multi-VALUES (chunks de até 500
// linhas, respeitando o limite de parâmetros do banco) — um round-trip para N
// linhas em vez de N (equivalente ao bulk_create do Django). No PostgreSQL os
// PKs são preenchidos de volta (RETURNING); nos demais drivers os structs não
// recebem o ID gerado (limitação em INSERT múltiplo). No Oracle, que não tem
// INSERT com várias linhas em VALUES, cada model é inserido em sequência (e
// aí recebe a PK).
func CreateAll[T any](db *database.DB, models []*T) error {
	return createAllInto(dbTarget(nil, db), models)
}

// CreateAllContext é CreateAll com context.
func CreateAllContext[T any](ctx context.Context, db *database.DB, models []*T) error {
	return createAllInto(dbTarget(ctx, db), models)
}

// CreateAllTx é a variante de CreateAll dentro de uma transação.
func CreateAllTx[T any](tx *database.Tx, models []*T) error {
	return createAllInto(txTarget(nil, tx), models)
}

func createAllInto[T any](t target, models []*T) error {
	if len(models) == 0 {
		return nil
	}
	for _, m := range models {
		if err := fire(t.ctx, Creating, m); err != nil {
			return hookErr(Creating, err)
		}
	}
	if err := insertAll(t, models); err != nil {
		return err
	}
	for _, m := range models {
		if err := fire(t.ctx, Created, m); err != nil {
			return hookErr(Created, err)
		}
	}
	return nil
}

func insertAll[T any](t target, models []*T) error {
	if err := checkSchema(t.schema); err != nil {
		return err
	}
	var zero T
	rt := reflect.TypeOf(zero)
	if rt == nil || rt.Kind() != reflect.Struct {
		return fmt.Errorf("orm: createall: T deve ser um struct concreto")
	}
	d := dialectOf(t.driver)
	if d == dialectOracle {
		for _, m := range models {
			if err := insertOne(t, m); err != nil {
				return err
			}
		}
		return nil
	}
	meta := cachedMeta(rt)
	cols := nonPKCols(meta)
	table := qualifiedTable(t.driver, t.schema, meta.Table)

	chunk := bulkChunkSize
	if len(cols) > 0 {
		chunk = min(chunk, max(1, d.maxParams()/len(cols)))
	}
	for start := 0; start < len(models); start += chunk {
		end := min(start+chunk, len(models))
		if err := insertChunk(t, meta, table, cols, models[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func insertChunk[T any](t target, meta *ModelMeta, table string, cols []string, chunk []*T) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES ", table, strings.Join(cols, ", "))
	args := make([]any, 0, len(chunk)*len(cols))

	for i, m := range chunk {
		phs, rowArgs, err := rowValues(meta, reflect.ValueOf(m).Elem())
		if err != nil {
			return err
		}
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteByte('(')
		sb.WriteString(strings.Join(phs, ", "))
		sb.WriteByte(')')
		args = append(args, rowArgs...)
	}

	sqlStr := sb.String()
	if isPG(t.driver) && meta.PKField != nil {
		sqlStr += " RETURNING " + meta.PKField.Column
		rows, done, err := queryRows(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), args)
		if err != nil {
			return fmt.Errorf("orm: createall: %w", err)
		}
		defer done()
		for i := 0; rows.Next() && i < len(chunk); i++ {
			pkVal := reflect.ValueOf(chunk[i]).Elem().Field(meta.PKField.GoIndex)
			if pkVal.CanAddr() {
				if err := rows.Scan(pkVal.Addr().Interface()); err != nil {
					return fmt.Errorf("orm: createall: scan pk: %w", err)
				}
			} else {
				var discard any
				_ = rows.Scan(&discard)
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("orm: createall: %w", err)
		}
		return nil
	}

	if _, err := execSQL(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), args); err != nil {
		return fmt.Errorf("orm: createall: %w", err)
	}
	return nil
}

// ── Save (UPDATE pelo struct, com trava otimista) ─────────────────────────────

// Save grava todas as colunas do model na linha da sua PK (UPDATE ... WHERE
// pk = ?). Não toca a PK, campos autonow_add/nanoid nem colunas kyrux:"hash"
// (para trocar senha, use Update com o texto novo). Campos autonow recebem
// CURRENT_TIMESTAMP.
//
// Trava otimista: se o model tiver um campo inteiro kyrux:"version", o
// UPDATE só acontece se a versão no banco ainda for a do struct, e ela é
// incrementada (no banco e no struct). Se outro processo salvou antes,
// devolve ErrStaleObject. Sem campo de versão, devolve sql.ErrNoRows quando
// a PK não existe.
func Save(db *database.DB, model any) error {
	return saveInto(dbTarget(nil, db), model)
}

// SaveContext é Save com context.
func SaveContext(ctx context.Context, db *database.DB, model any) error {
	return saveInto(dbTarget(ctx, db), model)
}

// SaveTx é Save dentro de uma transação.
func SaveTx(tx *database.Tx, model any) error {
	return saveInto(txTarget(nil, tx), model)
}

// saveInto dispara Updating, grava e dispara Updated.
func saveInto(t target, model any) error {
	if err := fire(t.ctx, Updating, model); err != nil {
		return hookErr(Updating, err)
	}
	if err := updateOne(t, model); err != nil {
		return err
	}
	if err := fire(t.ctx, Updated, model); err != nil {
		return hookErr(Updated, err)
	}
	return nil
}

func updateOne(t target, model any) error {
	if err := checkSchema(t.schema); err != nil {
		return err
	}
	v := reflect.ValueOf(model)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return fmt.Errorf("orm: save: passe um ponteiro para o model")
	}
	v = v.Elem()
	meta := cachedMeta(v.Type())
	if meta.PKField == nil {
		return fmt.Errorf("orm: save: model %s sem kyrux:\"pk\"", meta.Table)
	}

	var (
		sets    []string
		args    []any
		version *Field
	)
	for i := range meta.Fields {
		f := meta.Fields[i]
		switch {
		case f.IsPK, f.IsAutoNowAdd, f.IsNanoID, f.IsHash:
			continue
		case f.IsVersion:
			version = &meta.Fields[i]
			sets = append(sets, f.Column+" = "+f.Column+" + 1")
			continue
		case f.IsAutoNow:
			sets = append(sets, f.Column+" = CURRENT_TIMESTAMP")
			continue
		}
		val := v.Field(f.GoIndex).Interface()
		if f.IsEncrypt {
			var err error
			if val, err = protectValue(f, val, false); err != nil {
				return err
			}
		}
		sets = append(sets, f.Column+" = ?")
		args = append(args, val)
	}
	if len(sets) == 0 {
		return nil
	}

	var sb strings.Builder
	sb.WriteString("UPDATE ")
	sb.WriteString(qualifiedTable(t.driver, t.schema, meta.Table))
	sb.WriteString(" SET ")
	sb.WriteString(strings.Join(sets, ", "))
	sb.WriteString(" WHERE " + meta.PKField.Column + " = ?")
	args = append(args, v.Field(meta.PKField.GoIndex).Interface())
	if version != nil {
		sb.WriteString(" AND " + version.Column + " = ?")
		args = append(args, v.Field(version.GoIndex).Interface())
	}

	res, err := execSQL(t.ctx, t.exec, rewritePlaceholders(t.driver, sb.String()), args)
	if err != nil {
		return fmt.Errorf("orm: save: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil // driver sem RowsAffected: não dá para conferir
	}
	if n == 0 {
		if version != nil {
			return ErrStaleObject
		}
		return sql.ErrNoRows
	}
	if version != nil {
		fv := v.Field(version.GoIndex)
		fv.SetInt(fv.Int() + 1)
	}
	return nil
}

// ── Upsert ────────────────────────────────────────────────────────────────────

// Upsert insere model ou, se já existir uma linha com os mesmos valores nas
// colunas conflict (que precisam ter UNIQUE/PK no banco), atualiza essa
// linha — numa única instrução atômica, sem a corrida do GetOrCreate:
//
//	err := orm.Upsert(db, &Estoque{SKU: "A1", Qtd: 10}, []string{"sku"}, "qtd")
//
// update lista as colunas a atualizar no conflito; vazio = todas, exceto a
// PK, as colunas de conflict, autonow_add e nanoid. Por banco:
// PostgreSQL/SQLite usam ON CONFLICT, MySQL ON DUPLICATE KEY UPDATE, SQL
// Server e Oracle MERGE. A PK volta para o struct no PostgreSQL, SQLite,
// MySQL e SQL Server.
func Upsert(db *database.DB, model any, conflict []string, update ...string) error {
	return upsertInto(dbTarget(nil, db), model, conflict, update)
}

// UpsertContext é Upsert com context.
func UpsertContext(ctx context.Context, db *database.DB, model any, conflict []string, update ...string) error {
	return upsertInto(dbTarget(ctx, db), model, conflict, update)
}

// UpsertTx é Upsert dentro de uma transação.
func UpsertTx(tx *database.Tx, model any, conflict []string, update ...string) error {
	return upsertInto(txTarget(nil, tx), model, conflict, update)
}

func upsertInto(t target, model any, conflict, update []string) error {
	if err := checkSchema(t.schema); err != nil {
		return err
	}
	v := reflect.ValueOf(model)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return fmt.Errorf("orm: upsert: passe um ponteiro para o model")
	}
	v = v.Elem()
	meta := cachedMeta(v.Type())
	if len(conflict) == 0 {
		return fmt.Errorf("orm: upsert: informe ao menos uma coluna de conflito")
	}
	isConflict := map[string]bool{}
	for _, c := range conflict {
		if _, ok := meta.ColToField[c]; !ok {
			return fmt.Errorf("orm: upsert: coluna de conflito desconhecida: %q", c)
		}
		isConflict[c] = true
	}
	if len(update) == 0 {
		for _, f := range meta.Fields {
			if f.IsPK || f.IsAutoNowAdd || f.IsNanoID || isConflict[f.Column] {
				continue
			}
			update = append(update, f.Column)
		}
	} else {
		for _, c := range update {
			if _, ok := meta.ColToField[c]; !ok {
				return fmt.Errorf("orm: upsert: coluna desconhecida: %q", c)
			}
		}
	}

	cols := nonPKCols(meta)
	phs, args, err := rowValues(meta, v)
	if err != nil {
		return err
	}
	table := qualifiedTable(t.driver, t.schema, meta.Table)
	d := dialectOf(t.driver)
	pk := ""
	if meta.PKField != nil {
		pk = meta.PKField.Column
	}

	var sb strings.Builder
	returning := false
	switch d {
	case dialectPostgres, dialectSQLite:
		fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) ",
			table, strings.Join(cols, ", "), strings.Join(phs, ", "), strings.Join(conflict, ", "))
		if len(update) == 0 {
			sb.WriteString("DO NOTHING")
		} else {
			sets := make([]string, len(update))
			for i, c := range update {
				sets[i] = c + " = excluded." + c
			}
			sb.WriteString("DO UPDATE SET " + strings.Join(sets, ", "))
		}
		if pk != "" && len(update) > 0 {
			sb.WriteString(" RETURNING " + pk)
			returning = true
		}
	case dialectMySQL:
		fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES (%s) ON DUPLICATE KEY UPDATE ",
			table, strings.Join(cols, ", "), strings.Join(phs, ", "))
		var sets []string
		if pk != "" {
			// Faz LastInsertId devolver a PK da linha existente no conflito.
			sets = append(sets, pk+" = LAST_INSERT_ID("+pk+")")
		}
		for _, c := range update {
			sets = append(sets, c+" = VALUES("+c+")")
		}
		if len(sets) == 0 {
			sets = append(sets, conflict[0]+" = "+conflict[0])
		}
		sb.WriteString(strings.Join(sets, ", "))
	case dialectSQLServer, dialectOracle:
		src := make([]string, len(cols))
		for i, c := range cols {
			src[i] = phs[i] + " AS " + c
		}
		on := make([]string, len(conflict))
		for i, c := range conflict {
			on[i] = "tgt." + c + " = src." + c
		}
		srcCols := make([]string, len(cols))
		for i, c := range cols {
			srcCols[i] = "src." + c
		}
		if d == dialectSQLServer {
			fmt.Fprintf(&sb, "MERGE INTO %s WITH (HOLDLOCK) AS tgt USING (SELECT %s) AS src ON (%s)",
				table, strings.Join(src, ", "), strings.Join(on, " AND "))
		} else {
			fmt.Fprintf(&sb, "MERGE INTO %s tgt USING (SELECT %s FROM dual) src ON (%s)",
				table, strings.Join(src, ", "), strings.Join(on, " AND "))
		}
		if len(update) > 0 {
			sets := make([]string, len(update))
			for i, c := range update {
				sets[i] = "tgt." + c + " = src." + c
			}
			sb.WriteString(" WHEN MATCHED THEN UPDATE SET " + strings.Join(sets, ", "))
		}
		fmt.Fprintf(&sb, " WHEN NOT MATCHED THEN INSERT (%s) VALUES (%s)",
			strings.Join(cols, ", "), strings.Join(srcCols, ", "))
		if d == dialectSQLServer {
			if pk != "" {
				sb.WriteString(" OUTPUT INSERTED." + pk)
				returning = true
			}
			sb.WriteString(";") // MERGE no SQL Server exige o ponto e vírgula
		}
	default:
		return fmt.Errorf("orm: upsert: não suportado no driver %q", t.driver)
	}

	sqlStr := rewritePlaceholders(t.driver, sb.String())
	if returning {
		pkVal := v.Field(meta.PKField.GoIndex)
		err := scanRow(t.ctx, t.exec, sqlStr, args, pkVal.Addr().Interface())
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("orm: upsert: %w", err)
		}
		return nil
	}
	res, err := execSQL(t.ctx, t.exec, sqlStr, args)
	if err != nil {
		return fmt.Errorf("orm: upsert: %w", err)
	}
	if d == dialectMySQL && pk != "" {
		if id, err := res.LastInsertId(); err == nil && id > 0 {
			if pv := v.Field(meta.PKField.GoIndex); pv.CanInt() {
				pv.SetInt(id)
			}
		}
	}
	return nil
}

// ── utilidades ────────────────────────────────────────────────────────────────

// checkSchema recusa um schema que não seja identificador simples: ele entra
// no SQL como nome, sem placeholder (ver database.ValidSchema).
func checkSchema(schema string) error {
	if schema != "" && !database.ValidSchema(schema) {
		return fmt.Errorf("%w: %q", database.ErrInvalidSchema, schema)
	}
	return nil
}

// qualifiedTable prefixa o nome da tabela com o schema (entre aspas, no
// formato do banco), se definido. O schema já foi validado por checkSchema.
func qualifiedTable(driver, schema, table string) string {
	if schema != "" {
		return dialectOf(driver).quoteIdent(schema) + "." + table
	}
	return table
}

// isZeroValue reporta se um valor é o zero value do seu tipo.
func isZeroValue(val any) bool {
	if val == nil {
		return true
	}
	rv := reflect.ValueOf(val)
	if rv.Kind() == reflect.Ptr {
		return rv.IsNil()
	}
	// Num case com vários tipos, v continua any: "v == 0" compararia
	// any(int64(0)) com any(int(0)) e daria false. rv.IsZero cobre todos os
	// tipos numéricos e bool corretamente.
	switch v := val.(type) {
	case string:
		return v == ""
	case []byte:
		return len(v) == 0
	default:
		return rv.IsZero()
	}
}
