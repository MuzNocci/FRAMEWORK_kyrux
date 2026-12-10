// Package authz decide o que cada usuário pode fazer: gates (regras com
// nome) e policies (regras por model), no estilo do Laravel.
//
// Gate — uma regra com nome:
//
//	authz.Define("ver-relatorios", func(u *auth.User, _ ...any) bool { return u.IsStaff })
//
// Policy — um tipo com um método por ação, para um model:
//
//	type PostPolicy struct{}
//	func (PostPolicy) Update(u *auth.User, p *Post) bool { return p.AutorID == u.ID }
//	func (PostPolicy) Delete(u *auth.User, p *Post) bool { return u.IsAdmin }
//
//	authz.RegisterPolicy[*Post](PostPolicy{})
//
// Verificação (a policy é escolhida pelo tipo do primeiro argumento; a ação
// "update" chama o método Update, "view-any" chama ViewAny):
//
//	if authz.Allows(user, "update", post) { ... }
//	if err := authz.Authorize(user, "delete", post); err != nil { ... } // ErrForbidden
//
// Before roda antes de tudo (ex: superusuário pode tudo). Sem regra para a
// ação, a resposta é sempre "não" — negar por padrão.
package authz

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"unicode"

	"kyrux/core/router"
)

// ErrForbidden é devolvido por Authorize quando a ação não é permitida.
var ErrForbidden = errors.New("authz: ação não permitida")

type ability func(user any, args []any) (allowed, matched bool)

// Gate guarda as regras. Use o Gate padrão (funções do pacote) ou crie
// outros com New, por exemplo em testes.
type Gate struct {
	mu        sync.RWMutex
	abilities map[string]ability
	policies  map[reflect.Type]reflect.Value
	before    []func(user any, action string) (allowed, decided bool)
}

// New cria um Gate vazio.
func New() *Gate {
	return &Gate{abilities: map[string]ability{}, policies: map[reflect.Type]reflect.Value{}}
}

// Default é o Gate usado pelas funções do pacote.
var Default = New()

// DefineOn cria a regra name no gate g. U é o tipo do usuário (ex: *auth.User);
// usuário de outro tipo (ou nil) é negado sem chamar fn.
func DefineOn[U any](g *Gate, name string, fn func(user U, args ...any) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.abilities[name] = func(user any, args []any) (bool, bool) {
		u, ok := user.(U)
		if !ok || isNil(user) {
			return false, true
		}
		return fn(u, args...), true
	}
}

// Define cria a regra name no Gate padrão.
func Define[U any](name string, fn func(user U, args ...any) bool) { DefineOn(Default, name, fn) }

// RegisterPolicyOn associa policy ao tipo de model M no gate g. Os métodos
// de policy que contam são os que recebem (usuário, M) e devolvem bool.
func RegisterPolicyOn[M any](g *Gate, policy any) {
	var zero M
	t := reflect.TypeOf(&zero).Elem()
	g.mu.Lock()
	g.policies[t] = reflect.ValueOf(policy)
	g.mu.Unlock()
}

// RegisterPolicy associa policy ao tipo de model M no Gate padrão.
// Registre o tipo do jeito que você passa nas verificações (*Post ou Post).
func RegisterPolicy[M any](policy any) { RegisterPolicyOn[M](Default, policy) }

// Before registra uma checagem que roda antes de gates e policies. Devolva
// decided=false para seguir para as regras normais.
//
//	authz.Before(func(user any, _ string) (bool, bool) {
//	    if u, ok := user.(*auth.User); ok && u.IsAdmin { return true, true }
//	    return false, false
//	})
func (g *Gate) Before(fn func(user any, action string) (allowed, decided bool)) {
	g.mu.Lock()
	g.before = append(g.before, fn)
	g.mu.Unlock()
}

// Before registra uma checagem no Gate padrão.
func Before(fn func(user any, action string) (allowed, decided bool)) { Default.Before(fn) }

// Allows reporta se user pode executar action (com args, normalmente o model).
func (g *Gate) Allows(user any, action string, args ...any) bool {
	g.mu.RLock()
	before := g.before
	ab := g.abilities[action]
	var policy reflect.Value
	if len(args) > 0 && args[0] != nil {
		policy = g.policies[reflect.TypeOf(args[0])]
	}
	g.mu.RUnlock()

	for _, b := range before {
		if allowed, decided := b(user, action); decided {
			return allowed
		}
	}
	if isNil(user) {
		return false
	}
	if policy.IsValid() {
		if allowed, matched := callPolicy(policy, action, user, args); matched {
			return allowed
		}
	}
	if ab != nil {
		allowed, _ := ab(user, args)
		return allowed
	}
	return false
}

// Denies é o contrário de Allows.
func (g *Gate) Denies(user any, action string, args ...any) bool {
	return !g.Allows(user, action, args...)
}

// Authorize devolve ErrForbidden se a ação não for permitida.
func (g *Gate) Authorize(user any, action string, args ...any) error {
	if g.Allows(user, action, args...) {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrForbidden, action)
}

// Allows, Denies e Authorize no Gate padrão.
func Allows(user any, action string, args ...any) bool { return Default.Allows(user, action, args...) }
func Denies(user any, action string, args ...any) bool { return Default.Denies(user, action, args...) }
func Authorize(user any, action string, args ...any) error {
	return Default.Authorize(user, action, args...)
}

// callPolicy chama o método da policy correspondente à ação ("view-any" →
// ViewAny), passando o usuário e os argumentos.
func callPolicy(policy reflect.Value, action string, user any, args []any) (allowed, matched bool) {
	m := policy.MethodByName(methodName(action))
	if !m.IsValid() {
		return false, false
	}
	mt := m.Type()
	if mt.NumOut() != 1 || mt.Out(0).Kind() != reflect.Bool || mt.NumIn() != len(args)+1 {
		return false, false
	}
	in := make([]reflect.Value, 0, len(args)+1)
	for i, v := range append([]any{user}, args...) {
		rv := reflect.ValueOf(v)
		if !rv.IsValid() || !rv.Type().AssignableTo(mt.In(i)) {
			return false, true // tipo errado: nega
		}
		in = append(in, rv)
	}
	return m.Call(in)[0].Bool(), true
}

func methodName(action string) string {
	var b strings.Builder
	up := true
	for _, r := range action {
		if r == '-' || r == '_' || r == ' ' || r == '.' {
			up = true
			continue
		}
		if up {
			r = unicode.ToUpper(r)
			up = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice:
		return rv.IsNil()
	}
	return false
}

// ── middleware ────────────────────────────────────────────────────────────────

// UserResolver devolve o usuário da requisição (nil se não logado). O
// bootstrap configura um que lê a sessão (auth.GetUser); troque com
// SetUserResolver se usar outro mecanismo (ex: tokens de API).
type UserResolver func(ctx *router.Context) any

var resolver UserResolver

// SetUserResolver define como Can descobre o usuário da requisição.
func SetUserResolver(fn UserResolver) { resolver = fn }

// User devolve o usuário da requisição pelo resolver configurado (guardado
// no ctx: o resolver roda uma vez por requisição).
func User(ctx *router.Context) any {
	if v, ok := ctx.Get("authz.user"); ok {
		return v
	}
	if resolver == nil {
		return nil
	}
	u := resolver(ctx)
	ctx.Set("authz.user", u)
	return u
}

// Can é um middleware que só deixa passar quem pode executar action (regra
// sem argumentos — para checar um model específico, use Authorize na view).
// Sem permissão: 403.
//
//	router.Group("/relatorios", []router.URLPattern{
//	    router.Get("/", views.Relatorios, "relatorios"),
//	}, authz.Can("ver-relatorios"))
func Can(action string) router.MiddlewareFunc {
	return func(next router.HandlerFunc) router.HandlerFunc {
		return func(ctx *router.Context) {
			if !Allows(User(ctx), action) {
				ctx.Error(http.StatusForbidden)
				return
			}
			next(ctx)
		}
	}
}
