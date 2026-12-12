package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"kyrux/core/database"
	"kyrux/core/mail"
	"kyrux/core/orm"
	"kyrux/core/security/session"
)

type fakeSender struct{ sent []mail.Message }

func (f *fakeSender) Send(_ context.Context, m mail.Message) error {
	f.sent = append(f.sent, m)
	return nil
}

func setupAccount(t *testing.T) (*database.DB, func() *User) {
	t.Helper()
	t.Setenv("SECRET_KEY", "chave-de-teste-dos-links-com-32-chars!!")
	t.Setenv("MAIL_FROM", "Kyrux <no-reply@exemplo.com>")
	old := dbEnabled
	SetDBEnabled(true)
	t.Cleanup(func() { SetDBEnabled(old) })
	db := newUsersDB(t)
	if err := orm.EnsureSQLiteTable[EmailVerification](db); err != nil {
		t.Fatal(err)
	}
	email := "Alice@Exemplo.com"
	u := &User{Username: "alice", FirstName: "Alice", Email: &email, IsActive: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := u.SetPassword("senha-antiga-123"); err != nil {
		t.Fatal(err)
	}
	if err := orm.Create(db, u); err != nil {
		t.Fatal(err)
	}
	reload := func() *User {
		r, err := orm.FromDB[User](db).Where("id = ?", u.ID).First()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	return db, reload
}

func tokenFrom(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, "token=")
	if i < 0 {
		t.Fatalf("link sem token: %s", body)
	}
	tok := body[i+len("token="):]
	return strings.Fields(tok)[0]
}

func TestRedefinicaoDeSenhaCompleta(t *testing.T) {
	db, reload := setupAccount(t)
	sender := &fakeSender{}
	link := func(tok string) string { return "https://site/senha/nova/?token=" + tok }

	// e-mail inexistente: nada enviado, sem erro (não revela contas)
	if err := SendPasswordResetLink(context.Background(), db, sender, "ninguem@exemplo.com", link); err != nil || len(sender.sent) != 0 {
		t.Fatalf("e-mail inexistente: err=%v enviados=%d", err, len(sender.sent))
	}
	// e-mail existente, com caixa e espaços diferentes
	if err := SendPasswordResetLink(context.Background(), db, sender, "  alice@EXEMPLO.com ", link); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "Alice@Exemplo.com" || sender.sent[0].From != "Kyrux <no-reply@exemplo.com>" {
		t.Fatalf("mensagem = %+v", sender.sent)
	}
	tok := tokenFrom(t, sender.sent[0].Text)

	// sessões abertas do usuário são encerradas no reset
	store := session.NewStore(time.Hour)
	u := reload()
	key := "user:" + strconv.FormatInt(u.ID, 10)
	s1, _ := store.NewForKey(key)
	s2, _ := store.NewForKey(key)

	if _, err := UserFromPasswordResetToken(db, tok); err != nil {
		t.Fatalf("token válido recusado: %v", err)
	}
	if _, err := ResetPassword(db, store, tok, "senha-nova-456"); err != nil {
		t.Fatal(err)
	}
	if !reload().CheckPassword("senha-nova-456") {
		t.Fatal("senha nova não gravada")
	}
	if _, ok := store.Get(s1.ID); ok {
		t.Fatal("sessão 1 devia ter sido encerrada")
	}
	if _, ok := store.Get(s2.ID); ok {
		t.Fatal("sessão 2 devia ter sido encerrada")
	}
	// uso único: o mesmo link não vale mais
	if _, err := ResetPassword(db, nil, tok, "outra"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("link reutilizado: err = %v", err)
	}
}

func TestTokenDeResetAdulteradoOuExpirado(t *testing.T) {
	db, reload := setupAccount(t)
	u := reload()
	tok := PasswordResetToken(u)

	adulterado := tok[:len(tok)-3] + "abc"
	if _, err := UserFromPasswordResetToken(db, adulterado); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("adulterado: %v", err)
	}
	if _, err := UserFromPasswordResetToken(db, "lixo"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("malformado: %v", err)
	}
	// token de verificação de e-mail não serve para reset (finalidade diferente)
	if _, err := UserFromPasswordResetToken(db, EmailVerificationToken(u)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("token de outra finalidade: %v", err)
	}
	old := PasswordResetTTL
	PasswordResetTTL = -time.Minute
	expirado := PasswordResetToken(u)
	PasswordResetTTL = old
	if _, err := UserFromPasswordResetToken(db, expirado); !errors.Is(err, ErrLinkExpired) {
		t.Fatalf("expirado: %v", err)
	}
}

func TestVerificacaoDeEmail(t *testing.T) {
	db, reload := setupAccount(t)
	u := reload()
	if IsEmailVerified(db, u) {
		t.Fatal("começa não verificado")
	}
	sender := &fakeSender{}
	if err := SendEmailVerificationLink(context.Background(), sender, u, func(tok string) string {
		return "https://site/email/verificar/?token=" + tok
	}); err != nil {
		t.Fatal(err)
	}
	tok := tokenFrom(t, sender.sent[0].Text)
	if _, err := VerifyEmail(db, tok); err != nil {
		t.Fatal(err)
	}
	if !IsEmailVerified(db, reload()) {
		t.Fatal("devia estar verificado")
	}
	// clicar de novo não dá erro
	if _, err := VerifyEmail(db, tok); err != nil {
		t.Fatalf("segundo clique: %v", err)
	}

	// trocar o e-mail invalida a verificação e o link antigo
	novo := "alice.nova@exemplo.com"
	if err := orm.FromDB[User](db).Where("id = ?", u.ID).Update(map[string]any{"email": novo}); err != nil {
		t.Fatal(err)
	}
	if IsEmailVerified(db, reload()) {
		t.Fatal("e-mail novo não está verificado")
	}
	if _, err := VerifyEmail(db, tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("link do e-mail antigo: %v", err)
	}
}

func TestDeleteForKey(t *testing.T) {
	store := session.NewStore(time.Hour)
	a, _ := store.NewForKey("user:1")
	b, _ := store.NewForKey("user:1")
	c, _ := store.NewForKey("user:2")
	anon, _ := store.New()
	if n := store.DeleteForKey("user:1"); n != 2 {
		t.Fatalf("apagou %d, quer 2", n)
	}
	for _, s := range []*session.Session{a, b} {
		if _, ok := store.Get(s.ID); ok {
			t.Fatal("sessão de user:1 sobreviveu")
		}
	}
	for _, s := range []*session.Session{c, anon} {
		if _, ok := store.Get(s.ID); !ok {
			t.Fatal("sessão de outro usuário foi apagada")
		}
	}
	if store.DeleteForKey("") != 0 {
		t.Fatal("chave vazia é no-op")
	}
}
