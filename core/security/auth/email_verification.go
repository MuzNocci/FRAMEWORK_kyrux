package auth

// Verificação de e-mail.
//
//	// depois do cadastro (ou num botão "reenviar")
//	err := auth.SendEmailVerificationLink(ctx.Request.Context(), fw.Mail, user,
//	    func(token string) string { return "https://meusite.com.br/email/verificar/?token=" + token })
//
//	// rota do link
//	user, err := auth.VerifyEmail(fw.DB.Use(), ctx.Query("token"))
//
//	// rotas que exigem e-mail verificado
//	middleware.RequireVerifiedEmail(fw.DB.Use(), fw.Sessions, "/email/verifique/")
//
// O estado fica na tabela email_verifications (criada pelo makemigrations,
// como users), e não numa coluna nova de users — projetos existentes não
// precisam migrar nada para continuar funcionando. Trocar o e-mail da conta
// invalida a verificação anterior e os links já enviados.

import (
	"context"
	"errors"
	"kyrux/core/database"
	"kyrux/core/mail"
	"kyrux/core/orm"
	"strconv"
	"strings"
	"time"
)

const purposeVerify = "email-verification"

// EmailVerificationTTL é a validade do link de verificação. Padrão 24 horas.
var EmailVerificationTTL = 24 * time.Hour

// EmailVerification registra que user_id confirmou email.
type EmailVerification struct {
	ID         int64     `kyrux:"column:id,pk"`
	UserID     int64     `kyrux:"column:user_id,unique"`
	Email      string    `kyrux:"column:email,size:254"`
	VerifiedAt time.Time `kyrux:"column:verified_at"`
}

// EmailVerificationMessage monta o e-mail com o link de verificação.
var EmailVerificationMessage = func(u *User, link string) mail.Message {
	nome := u.FirstName
	if nome == "" {
		nome = u.Username
	}
	return mail.Message{
		Subject: "Confirme o seu e-mail",
		Text: "Olá, " + nome + ".\n\n" +
			"Para confirmar o seu endereço de e-mail, acesse:\n\n" +
			link + "\n\n" +
			"O link vale por " + strconv.Itoa(int(EmailVerificationTTL.Hours())) + " horas.\n" +
			"Se você não criou uma conta, ignore este e-mail.\n",
	}
}

func normEmail(u *User) string {
	if u.Email == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(*u.Email))
}

// EmailVerificationToken gera o token de verificação para o e-mail atual de u.
func EmailVerificationToken(u *User) string {
	return makeToken(purposeVerify, u.ID, EmailVerificationTTL, normEmail(u))
}

// SendEmailVerificationLink envia o link de verificação para o e-mail de u.
func SendEmailVerificationLink(ctx context.Context, sender mail.Sender, u *User, link func(token string) string) error {
	if sender == nil {
		return errors.New("auth: envio de e-mail não configurado (MAIL_ENABLED)")
	}
	email := normEmail(u)
	if email == "" {
		return errors.New("auth: usuário sem e-mail")
	}
	return send(ctx, sender, *u.Email, EmailVerificationMessage(u, link(EmailVerificationToken(u))))
}

// VerifyEmail valida o token e marca o e-mail atual do usuário como
// verificado. Clicar de novo num link válido não dá erro.
func VerifyEmail(db *database.DB, token string) (*User, error) {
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
	email := normEmail(u)
	if email == "" {
		return nil, ErrInvalidToken
	}
	if err := checkToken(purposeVerify, id, exp, sig, email); err != nil {
		return nil, err
	}
	if err := MarkEmailVerified(db, u); err != nil {
		return nil, err
	}
	return u, nil
}

// MarkEmailVerified marca o e-mail atual de u como verificado sem link (ex:
// cadastro por login social, ou um admin confirmando manualmente).
func MarkEmailVerified(db *database.DB, u *User) error {
	email := normEmail(u)
	if email == "" {
		return errors.New("auth: usuário sem e-mail")
	}
	if err := orm.FromDB[EmailVerification](db).Where("user_id = ?", u.ID).Delete(); err != nil {
		return err
	}
	return orm.Create(db, &EmailVerification{UserID: u.ID, Email: email, VerifiedAt: time.Now()})
}

// IsEmailVerified diz se o e-mail ATUAL de u está verificado.
func IsEmailVerified(db *database.DB, u *User) bool {
	email := normEmail(u)
	if email == "" {
		return false
	}
	v, err := orm.FromDB[EmailVerification](db).Where("user_id = ?", u.ID).First()
	return err == nil && v.Email == email
}
