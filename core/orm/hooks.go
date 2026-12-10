package orm

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"kyrux/core/database"
)

// ── eventos de model ──────────────────────────────────────────────────────────
//
// Dois jeitos de reagir à escrita de um model, que podem ser combinados:
//
//  1. Métodos no próprio model (ponteiro): BeforeCreate, AfterCreate,
//     BeforeUpdate, AfterUpdate, BeforeDelete, AfterDelete — todos com a
//     assinatura func(ctx context.Context) error.
//
//  2. Observers registrados de fora, com orm.On:
//
//     orm.On(orm.Hooks[Pedido]{
//         Created: func(ctx context.Context, p *Pedido) error { return notificar(p) },
//     })
//
// Disparam em Create/CreateAll (Creating/Created), Save (Updating/Updated) e
// DeleteModel (Deleting/Deleted). Um erro num Before*/…ing cancela a
// operação. Escritas em massa pelo Query (Update, Delete, Increment) e Upsert
// não disparam eventos — não há um model carregado para entregar.

// Event identifica o momento do ciclo de vida.
type Event int

const (
	Creating Event = iota
	Created
	Updating
	Updated
	Deleting
	Deleted
	eventCount
)

// Hooks agrupa os observers de um model T. Campos nil são ignorados.
type Hooks[T any] struct {
	Creating, Created func(ctx context.Context, m *T) error
	Updating, Updated func(ctx context.Context, m *T) error
	Deleting, Deleted func(ctx context.Context, m *T) error
}

type hookFn func(ctx context.Context, model any) error

type hookList struct {
	mu  sync.RWMutex
	fns [eventCount][]hookFn
}

var hooksReg sync.Map // reflect.Type (struct) → *hookList

// On registra observers para o model T. Chame no init ou no Register do app.
func On[T any](h Hooks[T]) {
	var zero T
	t := reflect.TypeOf(zero)
	v, _ := hooksReg.LoadOrStore(t, &hookList{})
	l := v.(*hookList)
	l.mu.Lock()
	defer l.mu.Unlock()
	for ev, fn := range map[Event]func(context.Context, *T) error{
		Creating: h.Creating, Created: h.Created,
		Updating: h.Updating, Updated: h.Updated,
		Deleting: h.Deleting, Deleted: h.Deleted,
	} {
		if fn != nil {
			f := fn
			l.fns[ev] = append(l.fns[ev], func(ctx context.Context, m any) error { return f(ctx, m.(*T)) })
		}
	}
}

// ClearHooks remove os observers de T (útil em testes).
func ClearHooks[T any]() {
	var zero T
	hooksReg.Delete(reflect.TypeOf(zero))
}

type (
	beforeCreater interface{ BeforeCreate(context.Context) error }
	afterCreater  interface{ AfterCreate(context.Context) error }
	beforeUpdater interface{ BeforeUpdate(context.Context) error }
	afterUpdater  interface{ AfterUpdate(context.Context) error }
	beforeDeleter interface{ BeforeDelete(context.Context) error }
	afterDeleter  interface{ AfterDelete(context.Context) error }
)

// fire dispara o evento ev para model (ponteiro para struct): primeiro o
// método do model, depois os observers, na ordem de registro.
func fire(ctx context.Context, ev Event, model any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	switch ev {
	case Creating:
		if m, ok := model.(beforeCreater); ok {
			err = m.BeforeCreate(ctx)
		}
	case Created:
		if m, ok := model.(afterCreater); ok {
			err = m.AfterCreate(ctx)
		}
	case Updating:
		if m, ok := model.(beforeUpdater); ok {
			err = m.BeforeUpdate(ctx)
		}
	case Updated:
		if m, ok := model.(afterUpdater); ok {
			err = m.AfterUpdate(ctx)
		}
	case Deleting:
		if m, ok := model.(beforeDeleter); ok {
			err = m.BeforeDelete(ctx)
		}
	case Deleted:
		if m, ok := model.(afterDeleter); ok {
			err = m.AfterDelete(ctx)
		}
	}
	if err != nil {
		return err
	}
	t := reflect.TypeOf(model)
	if t == nil || t.Kind() != reflect.Ptr {
		return nil
	}
	v, ok := hooksReg.Load(t.Elem())
	if !ok {
		return nil
	}
	l := v.(*hookList)
	l.mu.RLock()
	fns := l.fns[ev]
	l.mu.RUnlock()
	for _, fn := range fns {
		if err := fn(ctx, model); err != nil {
			return err
		}
	}
	return nil
}

var eventNames = [eventCount]string{"creating", "created", "updating", "updated", "deleting", "deleted"}

func hookErr(ev Event, err error) error {
	return fmt.Errorf("orm: evento %s: %w", eventNames[ev], err)
}

// ── DeleteModel ───────────────────────────────────────────────────────────────

// DeleteModel apaga o registro do model pela PK, disparando os eventos
// Deleting/Deleted. Em models com kyrux:"softdelete", só marca a data (e
// preenche o campo no struct).
func DeleteModel(db *database.DB, model any) error {
	return deleteModelInto(dbTarget(nil, db), model)
}

// DeleteModelContext é DeleteModel com context.
func DeleteModelContext(ctx context.Context, db *database.DB, model any) error {
	return deleteModelInto(dbTarget(ctx, db), model)
}

// DeleteModelTx é DeleteModel dentro de uma transação.
func DeleteModelTx(tx *database.Tx, model any) error {
	return deleteModelInto(txTarget(nil, tx), model)
}

func deleteModelInto(t target, model any) error {
	if err := checkSchema(t.schema); err != nil {
		return err
	}
	v := reflect.ValueOf(model)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return fmt.Errorf("orm: delete: passe um ponteiro para o model")
	}
	meta := cachedMeta(v.Elem().Type())
	if meta.PKField == nil {
		return fmt.Errorf("orm: delete: model %s sem kyrux:\"pk\"", meta.Table)
	}
	if err := fire(t.ctx, Deleting, model); err != nil {
		return hookErr(Deleting, err)
	}
	pk := v.Elem().Field(meta.PKField.GoIndex).Interface()
	table := qualifiedTable(t.driver, t.schema, meta.Table)
	var sqlStr string
	if sd := meta.SoftDelete; sd != nil {
		sqlStr = "UPDATE " + table + " SET " + sd.Column + " = ? WHERE " + meta.PKField.Column + " = ?"
		now := nowUTC()
		if _, err := execSQL(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), []any{now, pk}); err != nil {
			return fmt.Errorf("orm: delete: %w", err)
		}
		setSoftDeleted(v.Elem().Field(sd.GoIndex), now)
	} else {
		sqlStr = "DELETE FROM " + table + " WHERE " + meta.PKField.Column + " = ?"
		if _, err := execSQL(t.ctx, t.exec, rewritePlaceholders(t.driver, sqlStr), []any{pk}); err != nil {
			return fmt.Errorf("orm: delete: %w", err)
		}
	}
	if err := fire(t.ctx, Deleted, model); err != nil {
		return hookErr(Deleted, err)
	}
	return nil
}
