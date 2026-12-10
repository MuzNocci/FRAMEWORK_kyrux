// Package factory cria registros de exemplo para seeders e testes.
//
//	usuarios := factory.New(func(f *factory.Faker) auth.User {
//	    return auth.User{Username: f.Username(), Email: f.Email(), IsActive: true}
//	})
//
//	lista, err := usuarios.Count(20).Create(db)                       // grava 20
//	admin, err := usuarios.State(func(u *auth.User) { u.IsAdmin = true }).CreateOne(db)
//	soMemoria  := usuarios.Count(3).Make()                            // não grava
//
// Os dados vêm de Faker (nomes, e-mails, CPF/CNPJ válidos, datas…), em
// português do Brasil. factory.Seed(n) deixa a sequência reprodutível.
package factory

import (
	"context"

	"kyrux/core/database"
	"kyrux/core/orm"
)

// Factory monta valores de T. Os métodos devolvem uma cópia — a factory
// original pode ser reaproveitada com outras opções.
type Factory[T any] struct {
	def    func(f *Faker) T
	count  int
	states []func(*T)
	faker  *Faker
}

// New cria uma factory a partir da definição de um registro.
func New[T any](def func(f *Faker) T) *Factory[T] {
	return &Factory[T]{def: def, count: 1}
}

func (f *Factory[T]) clone() *Factory[T] {
	c := *f
	c.states = append([]func(*T){}, f.states...)
	return &c
}

// Count define quantos registros Make/Create produzem.
func (f *Factory[T]) Count(n int) *Factory[T] {
	c := f.clone()
	c.count = n
	return c
}

// State ajusta cada registro depois da definição (ex: tornar admin).
func (f *Factory[T]) State(fn func(*T)) *Factory[T] {
	c := f.clone()
	c.states = append(c.states, fn)
	return c
}

// WithFaker usa um Faker específico (ex: NewFaker(42) para resultado fixo).
func (f *Factory[T]) WithFaker(fk *Faker) *Factory[T] {
	c := f.clone()
	c.faker = fk
	return c
}

// Make cria os registros em memória, sem gravar.
func (f *Factory[T]) Make() []*T {
	fk := f.faker
	if fk == nil {
		fk = Default()
	}
	out := make([]*T, 0, f.count)
	for i := 0; i < f.count; i++ {
		v := f.def(fk)
		for _, st := range f.states {
			st(&v)
		}
		out = append(out, &v)
	}
	return out
}

// MakeOne cria um registro em memória.
func (f *Factory[T]) MakeOne() *T { return f.Count(1).Make()[0] }

// Create cria e grava os registros, um INSERT por registro — assim cada um
// volta com a PK preenchida em qualquer banco (para montar relações) e os
// eventos de model valem. Para milhares de linhas sem precisar das PKs, use
// orm.CreateAll(db, factory.Make()).
func (f *Factory[T]) Create(db *database.DB) ([]*T, error) {
	return f.CreateContext(context.Background(), db)
}

// CreateContext é Create com context.
func (f *Factory[T]) CreateContext(ctx context.Context, db *database.DB) ([]*T, error) {
	items := f.Make()
	for _, it := range items {
		if err := orm.CreateContext(ctx, db, it); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// CreateOne cria e grava um registro.
func (f *Factory[T]) CreateOne(db *database.DB) (*T, error) {
	items, err := f.Count(1).Create(db)
	if err != nil {
		return nil, err
	}
	return items[0], nil
}
