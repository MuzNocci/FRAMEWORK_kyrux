package auth

// Tokens assinados para links enviados por e-mail (redefinição de senha,
// verificação de e-mail). Não há tabela de tokens: o token carrega o id do
// usuário e a validade, e a assinatura HMAC-SHA256 (chave derivada do
// SECRET_KEY, uma por finalidade) cobre também um valor "amarrado" ao estado
// atual da conta — o hash da senha, no reset; o e-mail, na verificação.
// Quando esse valor muda (senha trocada, e-mail alterado), todo token antigo
// deixa de valer: na prática, o link de reset é de uso único.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"kyrux/core/environment"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrInvalidToken: token malformado, adulterado ou de outra finalidade —
	// ou já usado (a senha/e-mail mudou desde que foi gerado).
	ErrInvalidToken = errors.New("auth: link inválido ou já utilizado")
	// ErrLinkExpired: token íntegro, mas fora da validade.
	ErrLinkExpired = errors.New("auth: link expirado")
)

func purposeKey(purpose string) []byte {
	mac := hmac.New(sha256.New, []byte(environment.GetOr("SECRET_KEY", "")))
	mac.Write([]byte("kyrux/auth/" + purpose + "/v1"))
	return mac.Sum(nil)
}

func tokenSig(purpose string, userID, exp int64, bind string) []byte {
	mac := hmac.New(sha256.New, purposeKey(purpose))
	mac.Write([]byte(strconv.FormatInt(userID, 10) + "|" + strconv.FormatInt(exp, 10) + "|"))
	mac.Write([]byte(bind))
	return mac.Sum(nil)
}

func makeToken(purpose string, userID int64, ttl time.Duration, bind string) string {
	exp := time.Now().Add(ttl).Unix()
	sig := tokenSig(purpose, userID, exp, bind)
	return strconv.FormatInt(userID, 36) + "." + strconv.FormatInt(exp, 36) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// parseToken devolve o id do usuário e a validade, sem conferir a assinatura
// (que depende do estado atual da conta — ver checkToken).
func parseToken(token string) (userID, exp int64, sig []byte, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0, 0, nil, ErrInvalidToken
	}
	userID, err1 := strconv.ParseInt(parts[0], 36, 64)
	exp, err2 := strconv.ParseInt(parts[1], 36, 64)
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || userID <= 0 {
		return 0, 0, nil, ErrInvalidToken
	}
	return userID, exp, sig, nil
}

func checkToken(purpose string, userID, exp int64, sig []byte, bind string) error {
	if !hmac.Equal(sig, tokenSig(purpose, userID, exp, bind)) {
		return ErrInvalidToken
	}
	if time.Now().Unix() > exp {
		return ErrLinkExpired
	}
	return nil
}
