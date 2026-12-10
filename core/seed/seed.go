// Package seed popula o banco com dados iniciais ou de desenvolvimento.
// Registre os seeders no init de um arquivo do app; eles rodam na ordem de
// registro com "go run main.go seed" (ou só os nomeados: seed usuarios).
//
//	func init() {
//	    seed.Register("categorias", func(ctx context.Context, db *database.DB) error {
//	        return orm.CreateAll(db, []*Categoria{{Nome: "Livros"}, {Nome: "Jogos"}})
//	    })
//	    seed.Register("produtos-fake", func(ctx context.Context, db *database.DB) error {
//	        _, err := factory.New(func(f *factory.Faker) Produto {
//	            return Produto{Nome: f.Words(2), Preco: f.Float(5, 500, 2)}
//	        }).Count(50).Create(db)
//	        return err
//	    })
//	}
//
// Um erro interrompe a execução (os seeders seguintes não rodam). Para que um
// seeder seja tudo-ou-nada, use db.TransactionContext dentro dele.
package seed

import (
	"context"
	"fmt"
	"sync"

	"kyrux/core/database"
)

// Func é um seeder.
type Func func(ctx context.Context, db *database.DB) error

type entry struct {
	name string
	fn   Func
}

var (
	mu      sync.Mutex
	seeders []entry
)

// Register adiciona um seeder. Panic com nome repetido.
func Register(name string, fn Func) {
	mu.Lock()
	defer mu.Unlock()
	for _, e := range seeders {
		if e.name == name {
			panic(fmt.Sprintf("seed: seeder %q registrado duas vezes", name))
		}
	}
	seeders = append(seeders, entry{name, fn})
}

// Names lista os seeders na ordem de execução.
func Names() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, len(seeders))
	for i, e := range seeders {
		out[i] = e.name
	}
	return out
}

// Run executa os seeders names (todos, se vazio), na ordem de registro (ou
// na ordem pedida). report (opcional) é chamado antes de cada um.
func Run(ctx context.Context, db *database.DB, report func(name string), names ...string) error {
	mu.Lock()
	list := append([]entry(nil), seeders...)
	mu.Unlock()
	if len(names) > 0 {
		byName := map[string]entry{}
		for _, e := range list {
			byName[e.name] = e
		}
		list = list[:0]
		for _, n := range names {
			e, ok := byName[n]
			if !ok {
				return fmt.Errorf("seed: seeder %q não existe (disponíveis: %v)", n, Names())
			}
			list = append(list, e)
		}
	}
	for _, e := range list {
		if report != nil {
			report(e.name)
		}
		if err := e.fn(ctx, db); err != nil {
			return fmt.Errorf("seed: %s: %w", e.name, err)
		}
	}
	return nil
}
