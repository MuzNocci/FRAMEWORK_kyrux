package orm

import (
	"database/sql"
	"reflect"
	"time"
)

// nowUTC é o instante gravado no soft delete (variável para testes).
var nowUTC = func() time.Time { return time.Now().UTC() }

// setSoftDeleted grava t no campo kyrux:"softdelete" (*time.Time ou sql.NullTime).
func setSoftDeleted(f reflect.Value, t time.Time) {
	switch f.Type() {
	case nullTimeType:
		f.Set(reflect.ValueOf(sql.NullTime{Time: t, Valid: true}))
	default:
		f.Set(reflect.ValueOf(&t))
	}
}

// Trashed reporta se o model (ponteiro ou valor) está apagado com soft delete.
func Trashed(model any) bool {
	v := reflect.Indirect(reflect.ValueOf(model))
	sd := cachedMeta(v.Type()).SoftDelete
	if sd == nil {
		return false
	}
	f := v.Field(sd.GoIndex)
	if f.Type() == nullTimeType {
		return f.Interface().(sql.NullTime).Valid
	}
	return !f.IsNil()
}
