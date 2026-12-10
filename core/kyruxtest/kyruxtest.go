// Package kyruxtest ajuda a testar apps Kyrux: um cliente HTTP em memória
// (com cookies e CSRF automáticos), asserções de resposta, banco SQLite
// descartável e boot do framework com um .env de teste.
//
//	func TestCriarProduto(t *testing.T) {
//	    db := kyruxtest.SQLite(t)
//	    kyruxtest.Table[Produto](t, db)
//
//	    r := router.New()
//	    r.Use(csrf.Middleware)
//	    loja.Routes(r, db)
//
//	    c := kyruxtest.NewClient(t, r)
//	    c.PostForm("/produtos/", url.Values{"nome": {"Caneca"}, "preco": {"19,90"}}).
//	        AssertRedirect("/produtos/")
//	    c.Get("/produtos/").AssertOK().AssertSee("Caneca")
//	}
package kyruxtest

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"kyrux/core/bootstrap"
	"kyrux/core/database"
	"kyrux/core/orm"

	_ "modernc.org/sqlite"
)

// SQLite abre um banco SQLite novo num diretório temporário, fechado e
// apagado ao fim do teste. Não é registrado como banco "default" do ORM:
// passe-o adiante (orm.FromDB, repositórios) ou use RegisterDefault.
func SQLite(t testing.TB) *database.DB {
	t.Helper()
	db, err := database.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("kyruxtest: abrir sqlite: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// Table cria a tabela do model T no SQLite de teste.
func Table[T any](t testing.TB, db *database.DB) {
	t.Helper()
	if err := orm.EnsureSQLiteTable[T](db); err != nil {
		t.Fatalf("kyruxtest: criar tabela: %v", err)
	}
}

// RegisterDefault registra db como a conexão "default" do ORM (usada por
// orm.Query[T]() sem FromDB). É estado global: não rode esses testes com
// t.Parallel.
func RegisterDefault(t testing.TB, db *database.DB) {
	t.Helper()
	orm.Register("default", db)
}

// Boot sobe o framework com um .env temporário: APP_ENV=testing, chaves
// fortes geradas na hora, cache/fila em memória e sem banco — sobreponha o
// que precisar em env (ex.: DB_NAME/DB_DRIVER/DB_DSN para um banco).
// O framework é fechado ao fim do teste.
//
//	fw := kyruxtest.Boot(t, map[string]string{"QUEUE_ENABLED": "true"})
//	c := kyruxtest.NewClient(t, fw.Router)
func Boot(t testing.TB, env map[string]string) *bootstrap.Framework {
	t.Helper()
	vals := map[string]string{
		"APP_ENV":         "testing",
		"SECRET_KEY":      randHex(32),
		"PASSWORD_PEPPER": randHex(16),
		"ALLOWED_HOSTS":   "example.com,localhost,127.0.0.1",
		"CACHE_ENABLED":   "true",
		"CACHE_DRIVER":    "memory",
		"QUEUE_ENABLED":   "true",
		"QUEUE_DRIVER":    "memory",
		"MAIL_ENABLED":    "false",
		"ADMIN_ENABLED":   "false",
		"LOG_CHANNEL":     "stderr",
		"LOG_LEVEL":       "warn",
	}
	for k, v := range env {
		vals[k] = v
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// Blocos DB_* precisam começar por DB_NAME (ver environment.GetBlocks).
	var b strings.Builder
	var dbKeys []string
	for _, k := range keys {
		if strings.HasPrefix(k, "DB_") {
			dbKeys = append(dbKeys, k)
			continue
		}
		b.WriteString(k + "=" + vals[k] + "\n")
	}
	if len(dbKeys) > 0 {
		b.WriteString("DB_NAME=" + vals["DB_NAME"] + "\n")
		for _, k := range dbKeys {
			if k != "DB_NAME" {
				b.WriteString(k + "=" + vals[k] + "\n")
			}
		}
	}
	p := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	fw, err := bootstrap.Init(p)
	if err != nil {
		t.Fatalf("kyruxtest: boot: %v", err)
	}
	t.Cleanup(fw.Close)
	return fw
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
