package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"kyrux/core/database"
)

// PivotOps altera os vínculos de uma relação muitos-para-muitos
// (kyrux:"m2m:<pivô>") de um registro. Crie com Relate ou RelateTx:
//
//	err := orm.Relate(db, &post, "Tags").Attach(1, 2)
//	err  = orm.Relate(db, &post, "Tags").Detach(2)
//	err  = orm.Relate(db, &post, "Tags").Sync(1, 3)   // fica exatamente {1, 3}
type PivotOps struct {
	t     target
	rel   Relation
	owner any // valor da PK do registro
	err   error
}

// Relate prepara as operações de pivô da relação field de model.
func Relate(db *database.DB, model any, field string) *PivotOps {
	return newPivotOps(dbTarget(nil, db), model, field)
}

// RelateContext é Relate com context.
func RelateContext(ctx context.Context, db *database.DB, model any, field string) *PivotOps {
	return newPivotOps(dbTarget(ctx, db), model, field)
}

// RelateTx é Relate dentro de uma transação.
func RelateTx(tx *database.Tx, model any, field string) *PivotOps {
	return newPivotOps(txTarget(nil, tx), model, field)
}

func newPivotOps(t target, model any, field string) *PivotOps {
	p := &PivotOps{t: t}
	v := reflect.Indirect(reflect.ValueOf(model))
	if v.Kind() != reflect.Struct {
		p.err = fmt.Errorf("orm: relate: model deve ser struct ou ponteiro para struct")
		return p
	}
	meta := cachedMeta(v.Type())
	rel, ok := meta.Relations[field]
	if !ok || rel.Kind != RelManyToMany {
		p.err = fmt.Errorf("orm: relate: %s.%s não é uma relação kyrux:\"m2m:...\"", v.Type().Name(), field)
		return p
	}
	if meta.PKField == nil {
		p.err = fmt.Errorf("orm: relate: model %s sem kyrux:\"pk\"", meta.Table)
		return p
	}
	if err := checkSchema(t.schema); err != nil {
		p.err = err
		return p
	}
	p.rel = rel
	p.owner = v.Field(meta.PKField.GoIndex).Interface()
	return p
}

// Attach vincula ids (PKs do outro model). Vínculos que já existem são ignorados.
func (p *PivotOps) Attach(ids ...any) error {
	if p.err != nil || len(ids) == 0 {
		return p.err
	}
	current, err := p.current()
	if err != nil {
		return err
	}
	table := qualifiedTable(p.t.driver, p.t.schema, p.rel.Pivot)
	stmt := rewritePlaceholders(p.t.driver, "INSERT INTO "+table+" ("+p.rel.PivotLocal+", "+p.rel.PivotForeign+") VALUES (?, ?)")
	for _, id := range ids {
		k := keyString(id)
		if _, ok := current[k]; ok {
			continue
		}
		current[k] = id
		if _, err := execSQL(p.t.ctx, p.t.exec, stmt, []any{p.owner, id}); err != nil {
			return fmt.Errorf("orm: attach: %w", err)
		}
	}
	return nil
}

// Detach desvincula ids; sem argumentos, desvincula todos.
func (p *PivotOps) Detach(ids ...any) error {
	if p.err != nil {
		return p.err
	}
	table := qualifiedTable(p.t.driver, p.t.schema, p.rel.Pivot)
	sqlStr := "DELETE FROM " + table + " WHERE " + p.rel.PivotLocal + " = ?"
	args := []any{p.owner}
	if len(ids) > 0 {
		sqlStr += " AND " + p.rel.PivotForeign + " IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ") + ")"
		args = append(args, ids...)
	}
	if _, err := execSQL(p.t.ctx, p.t.exec, rewritePlaceholders(p.t.driver, sqlStr), args); err != nil {
		return fmt.Errorf("orm: detach: %w", err)
	}
	return nil
}

// Sync deixa vinculados exatamente ids: remove os que sobram e cria os que faltam.
func (p *PivotOps) Sync(ids ...any) error {
	if p.err != nil {
		return p.err
	}
	current, err := p.current()
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[keyString(id)] = true
	}
	var remove []any
	for k, raw := range current {
		if !want[k] {
			remove = append(remove, raw)
		}
	}
	if len(remove) > 0 {
		if err := p.Detach(remove...); err != nil {
			return err
		}
	}
	return p.Attach(ids...)
}

// IDs devolve as PKs vinculadas, como texto.
func (p *PivotOps) IDs() ([]string, error) {
	cur, err := p.current()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(cur))
	for k := range cur {
		out = append(out, k)
	}
	return out, nil
}

// current devolve os vínculos atuais: chave textual → valor lido do banco.
func (p *PivotOps) current() (map[string]any, error) {
	if p.err != nil {
		return nil, p.err
	}
	table := qualifiedTable(p.t.driver, p.t.schema, p.rel.Pivot)
	sqlStr := "SELECT " + p.rel.PivotForeign + " FROM " + table + " WHERE " + p.rel.PivotLocal + " = ?"
	rows, done, err := queryRows(p.t.ctx, p.t.exec, rewritePlaceholders(p.t.driver, sqlStr), []any{p.owner})
	if err != nil {
		return nil, fmt.Errorf("orm: pivô %s: %w", p.rel.Pivot, err)
	}
	defer done()
	out := map[string]any{}
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		v = rawScalar(v)
		out[keyString(v)] = v
	}
	return out, rows.Err()
}

// MorphType devolve o valor gravado em <nome>_type para registros que
// pertencem a T numa relação polimórfica (kyrux:"morph:<nome>"): a tabela de T.
//
//	c := Comentario{CommentableType: orm.MorphType[Post](), CommentableID: post.ID}
func MorphType[T any]() string { return metaOf[T]().Table }
