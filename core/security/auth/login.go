package auth

import (
	"errors"
	"fmt"
	"kyrux/core/database"
	"kyrux/core/orm"
	"kyrux/core/security/crypton"
	"kyrux/core/security/session"
	"log"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// ErrAuthDisabled é retornado quando DB_ENABLED=false — nenhuma operação de auth é executada.
var ErrAuthDisabled = errors.New("auth: banco de dados desabilitado")

// dbEnabled controla se o sistema de auth está ativo.
// Definido pelo bootstrap via SetDBEnabled — nunca alterar diretamente.
var dbEnabled bool

// SetDBEnabled ativa ou desativa o sistema de auth conforme DB_ENABLED no .env.
// Deve ser chamado uma única vez no bootstrap, antes de qualquer request.
func SetDBEnabled(enabled bool) { dbEnabled = enabled }

// IsDBEnabled informa se o sistema de auth está ativo.
func IsDBEnabled() bool { return dbEnabled }

// loginColumn é a coluna SQL usada para buscar o usuário no Login.
// loginFieldName é o nome do campo Go (ex: "Username", "Email") marcado com login.
// O padrão vem da tag kyrux:"login" do struct User; AUTH_LOGIN_FIELD no .env tem
// prioridade (ver SetLoginField). As duas colunas já existem na tabela users, então
// a escolha não exige migration — só que as contas tenham o campo escolhido preenchido.
var (
	loginColumn    = detectLoginColumn()
	loginFieldName = detectLoginFieldName()
)

// LoginFieldName retorna o nome do campo Go (não a coluna SQL) marcado com login no model User.
// Usado pelo CLI para determinar qual campo é obrigatório na criação de usuários.
func LoginFieldName() string { return loginFieldName }

// SetLoginField escolhe o campo usado para entrar: "username" ou "email"
// (AUTH_LOGIN_FIELD no .env). Vazio mantém o padrão da tag kyrux:"login".
// Chamado uma vez no boot (bootstrap e CLI), antes de qualquer request.
func SetLoginField(field string) error {
	switch strings.ToLower(strings.TrimSpace(field)) {
	case "":
	case "username":
		loginColumn, loginFieldName = "username", "Username"
	case "email":
		loginColumn, loginFieldName = "email", "Email"
	default:
		return fmt.Errorf("AUTH_LOGIN_FIELD=%q inválido — use username ou email", field)
	}
	return nil
}

// loginByEmail informa se o login em uso é por e-mail.
func loginByEmail() bool { return loginFieldName == "Email" }

// normalizeLogin padroniza o valor digitado: e-mail não diferencia maiúsculas
// nem espaços nas pontas; username é comparado exatamente como foi digitado.
func normalizeLogin(value string) string {
	if loginByEmail() {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return value
}

// loginWhere devolve o filtro SQL que localiza a conta pelo valor já normalizado.
func loginWhere() string {
	if loginByEmail() {
		return "LOWER(" + loginColumn + ") = ?"
	}
	return loginColumn + " = ?"
}

func detectLoginFieldName() string {
	t := reflect.TypeOf(User{})
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		for _, p := range strings.Split(f.Tag.Get("kyrux"), ",") {
			if strings.TrimSpace(p) == "login" {
				return f.Name
			}
		}
	}
	return "Username"
}

// detectLoginColumn lê as tags kyrux de User e retorna a coluna SQL do campo marcado
// com "login". Fallback: "username".
func detectLoginColumn() string {
	t := reflect.TypeOf(User{})
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		parts := strings.Split(f.Tag.Get("kyrux"), ",")
		isLogin := false
		col := authToSnake(f.Name)
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "login" {
				isLogin = true
			}
			if strings.HasPrefix(p, "column:") {
				col = strings.TrimPrefix(p, "column:")
			}
		}
		if isLogin {
			return col
		}
	}
	return "username"
}

// authToSnake converte CamelCase → snake_case sem importar o pacote orm.
// Espelho de orm.toSnake, com tratamento de acrônimos (UserID → user_id).
func authToSnake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsUpper(r) {
			if i > 0 && (!unicode.IsUpper(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// dummyHash equaliza o tempo de resposta quando o usuário não existe.
// Sem ele, "não encontrado" (~1 ms de query) vs "encontrado + Argon2" (~50 ms)
// revela por timing quais logins existem (user enumeration).
// Lazy: o primeiro uso gera o hash — evita custo de startup no CLI.
var (
	dummyHashOnce sync.Once
	dummyHash     string
)

// equalizeTiming roda uma verificação Argon2 descartável com o mesmo custo
// de um CheckPassword real. O resultado é ignorado de propósito.
func equalizeTiming(password string) {
	dummyHashOnce.Do(func() {
		if h, err := crypton.HashPassword("kyrux-timing-equalizer"); err == nil {
			dummyHash = h
		}
	})
	if dummyHash != "" {
		crypton.CheckPassword(password, dummyHash)
	}
}

// loginClientIP extrai o IP (sem porta) do request para chavear o throttle.
func loginClientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return strings.Trim(r.RemoteAddr, "[]")
}

// Login autentica o usuário pelo campo configurado (username ou email) e senha.
// Em caso de sucesso cria a sessão, grava o cookie e retorna a sessão.
// Os erros possíveis são ErrUserNotFound, ErrInactiveUser e ErrWrongPassword —
// na resposta ao cliente, prefira uma mensagem única ("credenciais inválidas")
// e reserve o erro específico para logs.
func Login(db *database.DB, store *session.Store, w http.ResponseWriter, r *http.Request, loginValue, password string) (*session.Session, error) {
	if !dbEnabled {
		return nil, ErrAuthDisabled
	}

	// Freio de brute-force por conta+IP: bloqueia após N falhas na janela,
	// mesmo sem o middleware RateLimit na rota (defesa em profundidade).
	loginValue = normalizeLogin(loginValue)
	throttleKey := loginValue + "|" + loginClientIP(r)
	if throttle.blocked(throttleKey) {
		return nil, ErrTooManyAttempts
	}

	user, err := orm.FromDB[User](db).Where(loginWhere(), loginValue).First()
	if err != nil {
		equalizeTiming(password)
		throttle.fail(throttleKey)
		return nil, ErrUserNotFound
	}
	// Verifica a senha antes de checar IsActive para que usuário inativo
	// e senha errada custem o mesmo tempo (sem vazar o estado da conta).
	passwordOK := user.CheckPassword(password)
	if !user.IsActive {
		throttle.fail(throttleKey)
		return nil, ErrInactiveUser
	}
	if !passwordOK {
		throttle.fail(throttleKey)
		return nil, ErrWrongPassword
	}
	throttle.reset(throttleKey)

	// Rotação de pepper/parâmetros do Argon2: com a senha conferida, refaz o
	// hash no formato atual. Falha aqui não impede o login.
	if crypton.NeedsRehash(user.Password) {
		if h, err := crypton.HashPassword(password); err == nil {
			if err := orm.FromDB[User](db).Where("id = ?", user.ID).Update(map[string]any{
				"password": crypton.Hashed(h),
			}); err != nil {
				log.Printf("auth: falha ao atualizar o hash da senha do usuário %d: %v", user.ID, err)
			}
		}
	}

	// Apagar sessão anônima existente antes de criar a autenticada (session fixation).
	if old, ok := session.FromRequest(r, store); ok {
		store.Delete(old.ID)
	}

	// Sessão ligada ao usuário: conta no limite por usuário (a mais antiga
	// cai quando ele passa do limite) e fica fora do teto de sessões
	// anônimas — um flood anônimo não bloqueia o login.
	sess, err := store.NewForKey("user:" + strconv.FormatInt(user.ID, 10))
	if err != nil {
		return nil, err
	}
	sess.Set("user_id", user.ID)
	sess.Set("username", user.Username)

	session.SetCookie(w, sess.ID, r.TLS != nil)
	return sess, nil
}

// Logout encerra a sessão ativa: remove do store e expira o cookie no cliente.
func Logout(store *session.Store, r *http.Request, w http.ResponseWriter) {
	if sess, ok := session.FromRequest(r, store); ok {
		store.Delete(sess.ID)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     session.CookieName(),
		Value:    "",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   session.SecureDefault(),
		SameSite: http.SameSiteStrictMode,
		Path:     "/",
	})
}

// GetUser retorna o User associado à sessão ativa do request.
// Retorna ErrUserNotFound se não houver sessão válida ou o usuário não existir.
func GetUser(db *database.DB, store *session.Store, r *http.Request) (*User, error) {
	if !dbEnabled {
		return nil, ErrAuthDisabled
	}
	sess, ok := session.FromRequest(r, store)
	if !ok {
		return nil, ErrUserNotFound
	}
	v, ok := sess.Get("user_id")
	if !ok {
		return nil, ErrUserNotFound
	}
	id, ok := v.(int64)
	if !ok {
		return nil, ErrUserNotFound
	}
	return orm.FromDB[User](db).Where("id = ?", id).First()
}

// NextURL lê o parâmetro ?next= do request e valida que é uma URL relativa,
// evitando open redirect. Retorna fallback se o parâmetro estiver ausente ou inválido.
func NextURL(r *http.Request, fallback string) string {
	next := r.URL.Query().Get("next")
	// "/\..." também é bloqueado: browsers normalizam \ para /, o que
	// transformaria "/\evil.com" em "//evil.com" (redirect externo).
	if next == "" || !strings.HasPrefix(next, "/") ||
		strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return fallback
	}
	return next
}
