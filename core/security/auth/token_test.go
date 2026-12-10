package auth

import (
	"errors"
	"testing"
	"time"

	"kyrux/core/security/crypton"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestTokenNaoUsaOSecretDireto(t *testing.T) {
	const secret = "segredo-de-teste-com-mais-de-32-caracteres"
	a := New(secret)
	tok, err := a.GenerateToken("7", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Assinatura com o SECRET_KEY cru (sem derivação) não pode valer.
	if _, err := crypton.Verify(tok, secret); err == nil {
		t.Fatal("token não deveria ser verificável com o SECRET_KEY sem derivação")
	}
	if c, err := a.ValidateToken(tok); err != nil || c.UserID != "7" {
		t.Fatalf("token válido recusado: %v", err)
	}
}

func TestTrocarSenhaInvalidaTokens(t *testing.T) {
	a := New("segredo-de-teste-com-mais-de-32-caracteres")
	hash := "$argon2id$hash-antigo"
	a.SetVersionFunc(func(string) (string, error) { return a.TokenVersionOf(hash), nil })
	tok, err := a.GenerateToken("1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ValidateToken(tok); err != nil {
		t.Fatalf("antes da troca: %v", err)
	}
	hash = "$argon2id$hash-novo"
	if _, err := a.ValidateToken(tok); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("depois de trocar a senha o token deveria cair, veio %v", err)
	}
}

func TestRevogacaoRedisValeEntreInstancias(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	const secret = "segredo-de-teste-com-mais-de-32-caracteres"
	a, b := New(secret), New(secret)
	a.SetRevocationStore(NewRedisRevocation(rdb))
	b.SetRevocationStore(NewRedisRevocation(rdb))

	tok, _ := a.GenerateToken("1", time.Hour)
	c, err := a.ValidateToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RevokeToken(c); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ValidateToken(tok); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("revogação feita numa réplica deveria valer na outra, veio %v", err)
	}
}
