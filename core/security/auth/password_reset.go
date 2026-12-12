package auth

// Redefinição de senha ("esqueci minha senha").
//
//	// 1) formulário "esqueci a senha" (POST com o e-mail)
//	err := auth.SendPasswordResetLink(ctx.Request.Context(), fw.DB.Use(), fw.Mail, email,
//	    func(token string) string { return "https://meusite.com.br/senha/nova/?token=" + token })
//	// responda sempre a mesma mensagem ("se o e-mail existir, enviamos o link")
//
//	// 2) formulário da nova senha (POST com token e senha)
//	user, err := auth.ResetPassword(fw.DB.Use(), fw.Sessions, token, novaSenha)
//
// O link vale por PasswordResetTTL e uma vez só: o token é amarrado ao hash
// atual da senha, que muda no reset. ResetPassword também encerra as sessões
// abertas do usuário. Limite as tentativas na rota com middleware.RateLimit.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"kyrux/core/database"
	"kyrux/core/environment"
	"kyrux/core/mail"
	"kyrux/core/orm"
	"kyrux/core/security/crypton"
	"kyrux/core/security/session"
	"strconv"
	"strings"
	"time"
)

const purposeReset = "password-reset"

// PasswordResetTTL é a validade do link de redefinição. Padrão 60 minutos.
var PasswordResetTTL = 60 * time.Minute

// PasswordResetMessage monta o e-mail com o link. Troque para usar o seu
// texto ou um template (render.Partial) — From vazio usa MAIL_FROM ou
// MAIL_USER do .env.
var PasswordResetMessage = func(u *User, link string) mail.Message {
	nome := u.FirstName
	if nome == "" {
		nome = u.Username
	}
	return mail.Message{
		Subject: "Redefinição de senha",
		Text: "Olá, " + nome + ".\n\n" +
			"Recebemos um pedido para redefinir a sua senha. Para criar uma nova, acesse:\n\n" +
			link + "\n\n" +
			"O link vale por " + strconv.Itoa(int(PasswordResetTTL.Minutes())) + " minutos e só pode ser usado uma vez.\n" +
			"Se você não pediu a redefinição, ignore este e-mail: a senha atual continua valendo.\n",
	}
}

// PasswordResetToken gera o token de redefinição para u.
func PasswordResetToken(u *User) string {
	return makeToken(purposeReset, u.ID, PasswordResetTTL, u.Password)
}

// UserFromPasswordResetToken valida o token e devolve o usuário — use para
// decidir se mostra o formulário de nova senha ou a mensagem de link inválido.
func UserFromPasswordResetToken(db *database.DB, token string) (*User, error) {
	if !dbEnabled {
		return nil, ErrAuthDisabled
	}
	id, exp, sig, err := parseToken(token)
	if err != nil {
		return nil, err
	}
	u, err := orm.FromDB[User](db).Where("id = ?", id).First()
	if err != nil {
		return nil, ErrInvalidToken
	}
	if err := checkToken(purposeReset, id, exp, sig, u.Password); err != nil {
		return nil, err
	}
	if !u.IsActive {
		return nil, ErrInactiveUser
	}
	return u, nil
}

// ResetPassword valida o token, grava a nova senha (Argon2id) e encerra as
// sessões abertas do usuário (store pode ser nil). Depois disso, o mesmo
// link não vale mais.
func ResetPassword(db *database.DB, store *session.Store, token, newPassword string) (*User, error) {
	u, err := UserFromPasswordResetToken(db, token)
	if err != nil {
		return nil, err
	}
	if newPassword == "" {
		return nil, errors.New("auth: a nova senha não pode ser vazia")
	}
	hash, err := crypton.HashPassword(newPassword)
	if err != nil {
		return nil, err
	}
	if err := orm.FromDB[User](db).Where("id = ?", u.ID).Update(map[string]any{
		"password":   crypton.Hashed(hash),
		"updated_at": time.Now(),
	}); err != nil {
		return nil, err
	}
	u.Password = hash
	if store != nil {
		store.DeleteForKey("user:" + strconv.FormatInt(u.ID, 10))
	}
	return u, nil
}

// SendPasswordResetLink procura o usuário ativo com o e-mail e envia o link.
// Se o e-mail não existir, não envia nada e devolve nil — a resposta ao
// visitante deve ser a mesma nos dois casos, para não revelar quais e-mails
// têm conta. link recebe o token e devolve a URL completa da página de nova
// senha.
func SendPasswordResetLink(ctx context.Context, db *database.DB, sender mail.Sender, email string, link func(token string) string) error {
	if !dbEnabled {
		return ErrAuthDisabled
	}
	if sender == nil {
		return errors.New("auth: envio de e-mail não configurado (MAIL_ENABLED)")
	}
	u, err := userByEmail(db, email)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrUserNotFound) {
			return nil
		}
		return err
	}
	if !u.IsActive || u.Email == nil {
		return nil
	}
	msg := PasswordResetMessage(u, link(PasswordResetToken(u)))
	return send(ctx, sender, *u.Email, msg)
}

func userByEmail(db *database.DB, email string) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, ErrUserNotFound
	}
	u, err := orm.FromDB[User](db).Where("LOWER(email) = ?", email).First()
	if err != nil {
		return nil, ErrUserNotFound
	}
	return u, nil
}

func send(ctx context.Context, sender mail.Sender, to string, msg mail.Message) error {
	msg.To = []string{to}
	if msg.From == "" {
		msg.From = environment.GetOr("MAIL_FROM", environment.Get("MAIL_USER"))
	}
	if err := sender.Send(ctx, msg); err != nil {
		return fmt.Errorf("auth: enviar e-mail: %w", err)
	}
	return nil
}
