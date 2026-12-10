package orm

import (
	"context"

	"kyrux/core/database"
)

// Prefetch carrega os registros R relacionados a um conjunto de chaves em
// UMA query e os agrupa pelo valor da FK — é o prefetch_related do Django,
// explícito e sem N+1 invisível:
//
//	posts, _ := orm.From[Post](db).All()
//	ids := make([]int64, len(posts))
//	for i, p := range posts { ids[i] = p.ID }
//
//	// 1 query: SELECT * FROM comentarios WHERE post_id IN (...)
//	porPost, _ := orm.Prefetch[Comentario](db, "post_id", ids,
//	    func(c *Comentario) int64 { return c.PostID })
//
//	for _, p := range posts {
//	    comentarios := porPost[p.ID] // []Comentario do post
//	}
//
// keyOf extrai de cada R o valor usado no agrupamento (a coluna col).
// Chaves duplicadas em keys são deduplicadas antes da query. Listas grandes
// são divididas em blocos automaticamente (uma query por bloco), respeitando
// os limites de cada banco (Oracle: 1000 itens por IN; SQL Server: 2100
// parâmetros) — não há limite no número de chaves.
//
// Para relações declaradas no model (kyrux:"rel:..."), Query.With faz o
// mesmo sem precisar do keyOf.
func Prefetch[R any, K comparable](db *database.DB, col string, keys []K, keyOf func(*R) K) (map[K][]R, error) {
	return prefetchChunks(func() *Query[R] { return FromDB[R](db) }, db.Driver, col, keys, keyOf)
}

// PrefetchContext é Prefetch com context.
func PrefetchContext[R any, K comparable](ctx context.Context, db *database.DB, col string, keys []K, keyOf func(*R) K) (map[K][]R, error) {
	return prefetchChunks(func() *Query[R] { return FromDB[R](db).Ctx(ctx) }, db.Driver, col, keys, keyOf)
}

// PrefetchTx é a variante de Prefetch dentro de uma transação.
func PrefetchTx[R any, K comparable](tx *database.Tx, col string, keys []K, keyOf func(*R) K) (map[K][]R, error) {
	return prefetchChunks(func() *Query[R] { return FromTx[R](tx) }, tx.Driver, col, keys, keyOf)
}

func prefetchChunks[R any, K comparable](newQ func() *Query[R], driver, col string, keys []K, keyOf func(*R) K) (map[K][]R, error) {
	if len(keys) == 0 {
		return map[K][]R{}, nil
	}
	uniq := dedupe(keys)
	per := min(dialectOf(driver).maxInList(), maxWhereInSize)
	var rels []R
	for start := 0; start < len(uniq); start += per {
		part, err := newQ().WhereIn(col, uniq[start:min(start+per, len(uniq))]).All()
		if err != nil {
			return nil, err
		}
		rels = append(rels, part...)
	}
	return groupByKey(rels, keyOf), nil
}

// dedupe remove duplicatas preservando a ordem de primeira ocorrência.
func dedupe[K comparable](keys []K) []any {
	seen := make(map[K]struct{}, len(keys))
	out := make([]any, 0, len(keys))
	for _, k := range keys {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

// groupByKey agrupa items pelo valor devolvido por keyOf.
func groupByKey[R any, K comparable](items []R, keyOf func(*R) K) map[K][]R {
	grouped := make(map[K][]R, len(items))
	for i := range items {
		k := keyOf(&items[i])
		grouped[k] = append(grouped[k], items[i])
	}
	return grouped
}
