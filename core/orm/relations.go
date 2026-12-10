package orm

import (
	"fmt"
	"reflect"
	"strings"
)

// loadRelations preenche, em items, as relações pedidas com With — uma
// query por relação (WHERE fk IN (...), em blocos), nunca uma por linha.
func (q *Query[T]) loadRelations(items []T) error {
	if len(q.with) == 0 || len(items) == 0 {
		return nil
	}
	slice := reflect.ValueOf(items)
	for _, name := range q.with {
		rel := q.meta.Relations[name]
		if err := q.loadRelation(slice, rel); err != nil {
			return fmt.Errorf("orm: with %s: %w", name, err)
		}
	}
	return nil
}

func (q *Query[T]) loadRelation(items reflect.Value, rel Relation) error {
	relMeta := cachedMeta(rel.Elem)
	switch rel.Kind {
	case RelManyToMany:
		return q.loadManyToMany(items, rel, relMeta)
	case RelMorphMany:
		return q.loadMorphMany(items, rel, relMeta)
	}
	if rel.Many {
		// tem muitos: rel.Column fica em R e aponta para a PK deste model.
		if q.meta.PKField == nil {
			return fmt.Errorf("model %s sem kyrux:\"pk\"", q.meta.Table)
		}
		fk, ok := relMeta.ColToField[rel.Column]
		if !ok {
			return fmt.Errorf("%s não tem a coluna %q", relMeta.Table, rel.Column)
		}
		keys := collectKeys(items, q.meta.PKField.GoIndex)
		rows, err := q.fetchRelated(relMeta, rel.Elem, rel.Column, keys, "", nil)
		if err != nil {
			return err
		}
		groups := map[any]reflect.Value{}
		for i := 0; i < rows.Len(); i++ {
			r := rows.Index(i)
			k := normKey(r.Field(fk.GoIndex))
			g, ok := groups[k]
			if !ok {
				g = reflect.MakeSlice(reflect.SliceOf(rel.Elem), 0, 4)
			}
			groups[k] = reflect.Append(g, r)
		}
		for i := 0; i < items.Len(); i++ {
			it := items.Index(i)
			g, ok := groups[normKey(it.Field(q.meta.PKField.GoIndex))]
			if !ok {
				g = reflect.MakeSlice(reflect.SliceOf(rel.Elem), 0, 0)
			}
			it.Field(rel.GoIndex).Set(g)
		}
		return nil
	}

	// pertence a: rel.Column fica neste model e aponta para a PK de R.
	fk, ok := q.meta.ColToField[rel.Column]
	if !ok {
		return fmt.Errorf("%s não tem a coluna %q", q.meta.Table, rel.Column)
	}
	if relMeta.PKField == nil {
		return fmt.Errorf("model %s sem kyrux:\"pk\"", relMeta.Table)
	}
	keys := collectKeys(items, fk.GoIndex)
	rows, err := q.fetchRelated(relMeta, rel.Elem, relMeta.PKField.Column, keys, "", nil)
	if err != nil {
		return err
	}
	byPK := map[any]reflect.Value{}
	for i := 0; i < rows.Len(); i++ {
		r := rows.Index(i)
		ptr := reflect.New(rel.Elem)
		ptr.Elem().Set(r)
		byPK[normKey(r.Field(relMeta.PKField.GoIndex))] = ptr
	}
	for i := 0; i < items.Len(); i++ {
		it := items.Index(i)
		if p, ok := byPK[normKey(it.Field(fk.GoIndex))]; ok {
			it.Field(rel.GoIndex).Set(p)
		}
	}
	return nil
}

// fetchRelated busca as linhas de R com col IN keys, em blocos que respeitam
// o limite de parâmetros do banco. extra (opcional) é uma condição a mais,
// com seus argumentos em extraArgs. Linhas apagadas com soft delete ficam de fora.
func (q *Query[T]) fetchRelated(meta *ModelMeta, elem reflect.Type, col string, keys []any, extra string, extraArgs []any) (reflect.Value, error) {
	out := reflect.MakeSlice(reflect.SliceOf(elem), 0, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	d := dialectOf(q.driver)
	per := min(d.maxInList(), maxWhereInSize)
	for start := 0; start < len(keys); start += per {
		chunk := keys[start:min(start+per, len(keys))]
		var sb strings.Builder
		sb.WriteString("SELECT * FROM ")
		sb.WriteString(qualifiedTable(q.driver, q.schema, meta.Table))
		sb.WriteString(" WHERE ")
		sb.WriteString(col)
		sb.WriteString(" IN (")
		for i := range chunk {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteByte('?')
		}
		sb.WriteByte(')')
		if meta.SoftDelete != nil {
			sb.WriteString(" AND " + meta.SoftDelete.Column + " IS NULL")
		}
		args := chunk
		if extra != "" {
			sb.WriteString(" AND (" + extra + ")")
			args = append(append([]any{}, chunk...), extraArgs...)
		}
		rows, done, err := queryRows(q.ctx, q.readExec(), rewritePlaceholders(q.driver, sb.String()), args)
		if err != nil {
			return out, err
		}
		part, err := scanRowsReflect(rows, meta, elem)
		done()
		if err != nil {
			return out, err
		}
		out = reflect.AppendSlice(out, part)
	}
	return out, nil
}

// collectKeys devolve os valores distintos (não nulos) do campo idx.
func collectKeys(items reflect.Value, idx int) []any {
	seen := map[any]bool{}
	var keys []any
	for i := 0; i < items.Len(); i++ {
		f := items.Index(i).Field(idx)
		if f.Kind() == reflect.Ptr {
			if f.IsNil() {
				continue
			}
			f = f.Elem()
		}
		k := normKey(f)
		if k == nil || seen[k] {
			continue
		}
		seen[k] = true
		keys = append(keys, f.Interface())
	}
	return keys
}

// normKey normaliza um valor de chave para comparação entre tipos inteiros
// diferentes (FK int64 x PK int, por exemplo) e ponteiros.
func normKey(v reflect.Value) any {
	if v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(v.Uint())
	case reflect.String:
		return v.String()
	}
	if v.CanInterface() && v.Type().Comparable() {
		return v.Interface()
	}
	return fmt.Sprint(v.Interface())
}

// loadManyToMany: lê os pares (local, estrangeira) da pivô e depois os R
// pela PK — duas queries por relação, qualquer que seja o número de linhas.
func (q *Query[T]) loadManyToMany(items reflect.Value, rel Relation, relMeta *ModelMeta) error {
	if q.meta.PKField == nil || relMeta.PKField == nil {
		return fmt.Errorf("muitos-para-muitos exige kyrux:\"pk\" em %s e %s", q.meta.Table, relMeta.Table)
	}
	keys := collectKeys(items, q.meta.PKField.GoIndex)
	pairs := map[string][]string{} // local → estrangeiras, na ordem da pivô
	var foreign []any
	seen := map[string]bool{}
	d := dialectOf(q.driver)
	per := min(d.maxInList(), maxWhereInSize)
	for start := 0; start < len(keys); start += per {
		chunk := keys[start:min(start+per, len(keys))]
		sqlStr := "SELECT " + rel.PivotLocal + ", " + rel.PivotForeign + " FROM " +
			qualifiedTable(q.driver, q.schema, rel.Pivot) + " WHERE " + rel.PivotLocal +
			" IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(chunk)), ", ") + ")"
		rows, done, err := queryRows(q.ctx, q.readExec(), rewritePlaceholders(q.driver, sqlStr), chunk)
		if err != nil {
			return err
		}
		for rows.Next() {
			var l, f any
			if err := rows.Scan(&l, &f); err != nil {
				done()
				return err
			}
			f = rawScalar(f)
			ls, fs := keyString(rawScalar(l)), keyString(f)
			pairs[ls] = append(pairs[ls], fs)
			if !seen[fs] {
				seen[fs] = true
				foreign = append(foreign, f)
			}
		}
		err = rows.Err()
		done()
		if err != nil {
			return err
		}
	}
	related, err := q.fetchRelated(relMeta, rel.Elem, relMeta.PKField.Column, foreign, "", nil)
	if err != nil {
		return err
	}
	byPK := map[string]reflect.Value{}
	for i := 0; i < related.Len(); i++ {
		r := related.Index(i)
		byPK[keyString(normKey(r.Field(relMeta.PKField.GoIndex)))] = r
	}
	for i := 0; i < items.Len(); i++ {
		it := items.Index(i)
		out := reflect.MakeSlice(reflect.SliceOf(rel.Elem), 0, 0)
		for _, f := range pairs[keyString(normKey(it.Field(q.meta.PKField.GoIndex)))] {
			if r, ok := byPK[f]; ok {
				out = reflect.Append(out, r)
			}
		}
		it.Field(rel.GoIndex).Set(out)
	}
	return nil
}

// loadMorphMany: R guarda <nome>_type (a tabela do dono) e <nome>_id.
func (q *Query[T]) loadMorphMany(items reflect.Value, rel Relation, relMeta *ModelMeta) error {
	if q.meta.PKField == nil {
		return fmt.Errorf("model %s sem kyrux:\"pk\"", q.meta.Table)
	}
	idf, ok := relMeta.ColToField[rel.Column]
	if !ok {
		return fmt.Errorf("%s não tem a coluna %q", relMeta.Table, rel.Column)
	}
	if _, ok := relMeta.ColToField[rel.MorphType]; !ok {
		return fmt.Errorf("%s não tem a coluna %q", relMeta.Table, rel.MorphType)
	}
	keys := collectKeys(items, q.meta.PKField.GoIndex)
	rows, err := q.fetchRelated(relMeta, rel.Elem, rel.Column, keys, rel.MorphType+" = ?", []any{q.meta.Table})
	if err != nil {
		return err
	}
	groups := map[any]reflect.Value{}
	for i := 0; i < rows.Len(); i++ {
		r := rows.Index(i)
		k := normKey(r.Field(idf.GoIndex))
		g, ok := groups[k]
		if !ok {
			g = reflect.MakeSlice(reflect.SliceOf(rel.Elem), 0, 4)
		}
		groups[k] = reflect.Append(g, r)
	}
	for i := 0; i < items.Len(); i++ {
		it := items.Index(i)
		g, ok := groups[normKey(it.Field(q.meta.PKField.GoIndex))]
		if !ok {
			g = reflect.MakeSlice(reflect.SliceOf(rel.Elem), 0, 0)
		}
		it.Field(rel.GoIndex).Set(g)
	}
	return nil
}

// rawScalar converte []byte (MySQL e alguns drivers devolvem assim) em string.
func rawScalar(v any) any {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return v
}

// keyString é a forma de comparar chaves vindas do driver (any) com as
// lidas dos structs: 7, int32(7), "7" e []byte("7") viram "7".
func keyString(v any) string { return fmt.Sprint(rawScalar(v)) }
