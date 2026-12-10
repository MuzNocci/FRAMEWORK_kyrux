package cli

import (
	"kyrux/core/database"
	"kyrux/core/security/crypton"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRotateTableRecifraSoChaveAntiga(t *testing.T) {
	k1 := "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // 32 bytes base64
	k2 := "ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
	if err := crypton.SetEncryptionKeys("1:" + k1); err != nil {
		t.Fatal(err)
	}
	old, _ := crypton.Encrypt("segredo")
	t.Cleanup(func() { crypton.SetEncryptionKey("") })

	db, err := database.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE docs (id INTEGER PRIMARY KEY, cpf TEXT, nota TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO docs (id, cpf, nota) VALUES (1, ?, NULL), (2, 'texto puro', NULL)`, old)

	if err := crypton.SetEncryptionKeys("2:" + k2 + ",1:" + k1); err != nil {
		t.Fatal(err)
	}
	n, err := rotateTable(db, "docs", "id", []string{"cpf", "nota"}, true)
	if err != nil || n != 1 {
		t.Fatalf("dry-run: n=%d err=%v", n, err)
	}
	var v string
	db.QueryRow(`SELECT cpf FROM docs WHERE id = 1`).Scan(&v)
	if v != old {
		t.Fatal("dry-run gravou")
	}

	if n, err = rotateTable(db, "docs", "id", []string{"cpf", "nota"}, false); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	db.QueryRow(`SELECT cpf FROM docs WHERE id = 1`).Scan(&v)
	if !strings.HasPrefix(v, "$enc$2$") {
		t.Fatalf("esperava chave 2, veio %q", v)
	}
	if plain, _ := crypton.Decrypt(v); plain != "segredo" {
		t.Fatalf("decrypt = %q", plain)
	}
	if n, _ = rotateTable(db, "docs", "id", []string{"cpf"}, false); n != 0 {
		t.Fatalf("segunda rodada deveria ser 0, veio %d", n)
	}
	if _, err := rotateTable(db, "docs; DROP", "id", []string{"cpf"}, false); err == nil {
		t.Fatal("nome inválido aceito")
	}
}
