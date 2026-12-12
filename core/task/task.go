// Package task roda trabalho em paralelo dentro de uma requisição — por
// exemplo, três consultas independentes de uma página: o tempo total cai da
// soma das três para o tempo da mais lenta.
//
//	var pedidos []Pedido
//	var total int64
//	err := task.All(ctx.Request.Context(),
//	    func(c context.Context) (err error) {
//	        pedidos, err = orm.From[Pedido]("default").Ctx(c).Limit(20).All()
//	        return
//	    },
//	    func(c context.Context) (err error) {
//	        total, err = orm.From[Pedido]("default").Ctx(c).Count()
//	        return
//	    },
//	)
//
//	usuario, pedidos, err := task.Both(ctx.Request.Context(), buscarUsuario, buscarPedidos)
//
// Diferenças para um errgroup comum:
//
//   - panic numa tarefa vira erro (*PanicError, com a stack) — não derruba o
//     processo nem a requisição;
//   - no primeiro erro, o context das outras tarefas é cancelado (consultas
//     com .Ctx(c) param no banco);
//   - a última tarefa roda na própria goroutine de quem chamou: All com N
//     funções cria N-1 goroutines, e com uma função só não cria nenhuma.
//
// Não use o *router.Context dentro das tarefas para escrever a resposta ou
// para ctx.Set — ele não é seguro entre goroutines. Leia o que precisar antes
// (parâmetros, usuário) e devolva os resultados por variáveis, como acima.
package task

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
)

// PanicError é o erro devolvido quando uma tarefa entra em panic.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("task: panic: %v", e.Value) }

// run executa fn convertendo panic em *PanicError.
func run(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return fn(ctx)
}

// All roda as funções em paralelo e espera todas terminarem. Devolve o
// primeiro erro (na ordem em que aconteceu); ao primeiro erro, cancela o
// context entregue às demais.
func All(ctx context.Context, fns ...func(context.Context) error) error {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return run(ctx, fns[0])
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
	)
	fail := func(err error) {
		once.Do(func() {
			firstErr = err
			cancel()
		})
	}
	last := len(fns) - 1
	wg.Add(last)
	for _, fn := range fns[:last] {
		go func(fn func(context.Context) error) {
			defer wg.Done()
			if err := run(ctx, fn); err != nil {
				fail(err)
			}
		}(fn)
	}
	if err := run(ctx, fns[last]); err != nil {
		fail(err)
	}
	wg.Wait()
	return firstErr
}

// Both roda duas funções com resultados de tipos diferentes em paralelo.
func Both[A, B any](ctx context.Context,
	fa func(context.Context) (A, error),
	fb func(context.Context) (B, error),
) (A, B, error) {
	var a A
	var b B
	err := All(ctx,
		func(c context.Context) (err error) { a, err = fa(c); return },
		func(c context.Context) (err error) { b, err = fb(c); return },
	)
	return a, b, err
}

// Three roda três funções com resultados de tipos diferentes em paralelo.
func Three[A, B, C any](ctx context.Context,
	fa func(context.Context) (A, error),
	fb func(context.Context) (B, error),
	fc func(context.Context) (C, error),
) (A, B, C, error) {
	var a A
	var b B
	var c C
	err := All(ctx,
		func(x context.Context) (err error) { a, err = fa(x); return },
		func(x context.Context) (err error) { b, err = fb(x); return },
		func(x context.Context) (err error) { c, err = fc(x); return },
	)
	return a, b, c, err
}

// Map aplica fn a cada item em paralelo, com no máximo limit execuções ao
// mesmo tempo (limit <= 0: sem limite). O resultado mantém a ordem de items.
func Map[T, R any](ctx context.Context, items []T, limit int, fn func(context.Context, T) (R, error)) ([]R, error) {
	out := make([]R, len(items))
	if len(items) == 0 {
		return out, nil
	}
	if limit <= 0 || limit > len(items) {
		limit = len(items)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
		next     = make(chan int)
	)
	worker := func() {
		defer wg.Done()
		for i := range next {
			err := run(ctx, func(c context.Context) (err error) {
				out[i], err = fn(c, items[i])
				return
			})
			if err != nil {
				once.Do(func() { firstErr = err; cancel() })
			}
		}
	}
	wg.Add(limit)
	for w := 0; w < limit; w++ {
		go worker()
	}
feed:
	for i := range items {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if firstErr == nil && ctx.Err() != nil {
		// o context de quem chamou foi cancelado antes de tudo rodar
		if parentErr := context.Cause(ctx); parentErr != nil && parentErr != context.Canceled {
			return out, parentErr
		}
	}
	return out, firstErr
}
