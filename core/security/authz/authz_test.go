package authz

import (
	"errors"
	"net/http/httptest"
	"testing"

	"kyrux/core/router"
)

type usuario struct {
	ID    int64
	Admin bool
	Staff bool
}

type post struct{ AutorID int64 }

type postPolicy struct{}

func (postPolicy) Update(u *usuario, p *post) bool  { return p.AutorID == u.ID }
func (postPolicy) ViewAny(u *usuario, p *post) bool { return true }

func TestGatesPoliciesEBefore(t *testing.T) {
	g := New()
	DefineOn(g, "ver-relatorios", func(u *usuario, _ ...any) bool { return u.Staff })
	RegisterPolicyOn[*post](g, postPolicy{})

	ana, bia := &usuario{ID: 1, Staff: true}, &usuario{ID: 2}
	p := &post{AutorID: 1}

	if !g.Allows(ana, "ver-relatorios") || g.Allows(bia, "ver-relatorios") {
		t.Fatal("gate")
	}
	if !g.Allows(ana, "update", p) || g.Allows(bia, "update", p) {
		t.Fatal("policy update")
	}
	if !g.Allows(bia, "view-any", p) {
		t.Fatal("policy view-any → ViewAny")
	}
	if g.Allows(ana, "delete", p) {
		t.Fatal("ação sem regra deve ser negada")
	}
	if g.Allows(nil, "ver-relatorios") || g.Allows((*usuario)(nil), "update", p) {
		t.Fatal("usuário nil deve ser negado")
	}
	if g.Allows("texto", "ver-relatorios") {
		t.Fatal("usuário de outro tipo deve ser negado")
	}
	if err := g.Authorize(bia, "update", p); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Authorize = %v", err)
	}
	g.Before(func(user any, _ string) (bool, bool) {
		if u, ok := user.(*usuario); ok && u.Admin {
			return true, true
		}
		return false, false
	})
	if !g.Allows(&usuario{ID: 9, Admin: true}, "delete", p) {
		t.Fatal("Before de admin")
	}
}

func TestMiddlewareCan(t *testing.T) {
	old := Default
	Default = New()
	t.Cleanup(func() { Default = old; resolver = nil })
	Define("painel", func(u *usuario, _ ...any) bool { return u.Staff })

	var atual *usuario
	SetUserResolver(func(*router.Context) any { return atual })
	r := router.New()
	router.Include(r, []router.URLPattern{router.Group("/painel", []router.URLPattern{
		router.Get("/", func(c *router.Context) { c.JSON(200, nil) }, "authz_painel"),
	}, Can("painel"))})

	for _, tc := range []struct {
		u    *usuario
		want int
	}{{nil, 403}, {&usuario{}, 403}, {&usuario{Staff: true}, 200}} {
		atual = tc.u
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/painel/", nil))
		if w.Code != tc.want {
			t.Fatalf("usuário %+v: status %d, quer %d", tc.u, w.Code, tc.want)
		}
	}
}
