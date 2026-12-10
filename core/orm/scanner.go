package orm

import (
	"database/sql"
	"fmt"
	"kyrux/core/security/crypton"
	"reflect"
)

// scanPlan é o mapeamento coluna→campo computado UMA vez por result set:
// índice do campo Go por coluna (-1 = descarta) e posições cifradas.
// Sem isso, cada linha pagaria linhas×colunas lookups de map.
type scanPlan struct {
	cols     []string
	fieldIdx []int
	encCols  []int
}

func buildScanPlan(cols []string, meta *ModelMeta) scanPlan {
	plan := scanPlan{cols: cols, fieldIdx: make([]int, len(cols))}
	for i, col := range cols {
		plan.fieldIdx[i] = -1
		if f, ok := meta.ColToField[col]; ok {
			plan.fieldIdx[i] = f.GoIndex
			if f.IsEncrypt {
				plan.encCols = append(plan.encCols, i)
			}
		}
	}
	return plan
}

// scanOne escaneia a linha atual de rows em um novo T seguindo o plano.
func scanOne[T any](rows *sql.Rows, plan scanPlan, dests []any, discard *any) (T, error) {
	var zero T
	err := scanInto(rows, plan, reflect.ValueOf(&zero).Elem(), dests, discard)
	return zero, err
}

// scanInto escaneia a linha atual de rows no struct v (endereçável).
func scanInto(rows *sql.Rows, plan scanPlan, v reflect.Value, dests []any, discard *any) error {
	for i := range plan.cols {
		if gi := plan.fieldIdx[i]; gi >= 0 {
			fv := v.Field(gi)
			if fv.CanAddr() {
				dests[i] = fv.Addr().Interface()
				continue
			}
		}
		// Coluna sem campo correspondente: descarta silenciosamente.
		dests[i] = discard
	}

	if err := rows.Scan(dests...); err != nil {
		return fmt.Errorf("orm: scan: %w", err)
	}

	// Decifra campos marcados com kyrux:"encrypt". Fail-closed: chave errada
	// ou dado corrompido abortam o scan — nunca devolvem o struct com
	// ciphertext bruto no campo, o que passaria despercebido para o
	// chamador como se fosse o valor real.
	for _, i := range plan.encCols {
		if err := decryptField(v.Field(plan.fieldIdx[i])); err != nil {
			return fmt.Errorf("orm: decrypt coluna %s: %w", plan.cols[i], err)
		}
	}
	return nil
}

// decryptField decifra no lugar um campo string, *string, []byte ou
// sql.NullString (os tipos aceitos por kyrux:"encrypt").
func decryptField(fv reflect.Value) error {
	if !fv.CanSet() {
		return nil
	}
	switch {
	case fv.Kind() == reflect.String:
		dec, err := crypton.Decrypt(fv.String())
		if err != nil {
			return err
		}
		fv.SetString(dec)
	case fv.Kind() == reflect.Ptr && fv.Type().Elem().Kind() == reflect.String:
		if fv.IsNil() {
			return nil
		}
		dec, err := crypton.Decrypt(fv.Elem().String())
		if err != nil {
			return err
		}
		fv.Elem().SetString(dec)
	case fv.Kind() == reflect.Slice && fv.Type().Elem().Kind() == reflect.Uint8:
		if fv.IsNil() {
			return nil
		}
		dec, err := crypton.Decrypt(string(fv.Bytes()))
		if err != nil {
			return err
		}
		fv.SetBytes([]byte(dec))
	case fv.Type() == nullStringType:
		ns := fv.Interface().(sql.NullString)
		if !ns.Valid {
			return nil
		}
		dec, err := crypton.Decrypt(ns.String)
		if err != nil {
			return err
		}
		fv.Set(reflect.ValueOf(sql.NullString{String: dec, Valid: true}))
	}
	return nil
}

// scanRowsReflect é scanRows para um tipo conhecido só em runtime (usado
// pelo carregamento de relações): devolve um reflect.Value []elem.
func scanRowsReflect(rows *sql.Rows, meta *ModelMeta, elem reflect.Type) (reflect.Value, error) {
	out := reflect.MakeSlice(reflect.SliceOf(elem), 0, 8)
	cols, err := rows.Columns()
	if err != nil {
		return out, fmt.Errorf("orm: columns: %w", err)
	}
	plan := buildScanPlan(cols, meta)
	dests := make([]any, len(cols))
	var discard any
	for rows.Next() {
		item := reflect.New(elem).Elem()
		if err := scanInto(rows, plan, item, dests, &discard); err != nil {
			return out, err
		}
		out = reflect.Append(out, item)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("orm: rows: %w", err)
	}
	return out, nil
}

// scanRows converte sql.Rows em []T mapeando colunas para campos do struct via ModelMeta.
func scanRows[T any](rows *sql.Rows, meta *ModelMeta) ([]T, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("orm: columns: %w", err)
	}
	plan := buildScanPlan(cols, meta)
	dests := make([]any, len(cols))
	var discard any
	var results []T

	for rows.Next() {
		item, err := scanOne[T](rows, plan, dests, &discard)
		if err != nil {
			return nil, err
		}
		results = append(results, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orm: rows: %w", err)
	}
	return results, nil
}

// eachRow itera rows chamando fn por linha — streaming, memória O(1).
func eachRow[T any](rows *sql.Rows, meta *ModelMeta, fn func(*T) error) error {
	cols, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("orm: columns: %w", err)
	}
	plan := buildScanPlan(cols, meta)
	dests := make([]any, len(cols))
	var discard any

	for rows.Next() {
		item, err := scanOne[T](rows, plan, dests, &discard)
		if err != nil {
			return err
		}
		if err := fn(&item); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("orm: rows: %w", err)
	}
	return nil
}
