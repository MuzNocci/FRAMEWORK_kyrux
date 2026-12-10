package kyruxtest

import (
	"net/url"
	"testing"
	"time"

	"kyrux/core/orm"
	"kyrux/core/router"
	"kyrux/core/security/auth"
	"kyrux/core/security/csrf"
	"kyrux/core/security/session"
)

type nota struct {
	ID    int64  `db:"id" kyrux:"pk"`
	Texto string `db:"texto"`
}

func (nota) TableName() string { return "notas" }

type notaForm struct {
	Texto string `form:"texto" validate:"required|min:3"`
}

func TestClienteFormularioCSRFEJSON(t *testing.T) {
	csrf.SetSecret("segredo-de-teste-com-mais-de-32-caracteres")
	db := SQLite(t)
	Table[nota](t, db)

	r := router.New()
	r.Use(csrf.Middleware)
	router.Include(r, []router.URLPattern{
		router.Post("/notas/", func(ctx *router.Context) {
			var f notaForm
			if errs := ctx.Validate(&f); errs != nil {
				ctx.JSON(422, map[string]any{"errors": errs})
				return
			}
			n := nota{Texto: f.Texto}
			if err := orm.CreateContext(ctx.Request.Context(), db, &n); err != nil {
				t.Fatal(err)
			}
			ctx.Redirect("/notas/", 303)
		}, ""),
		router.Get("/notas/", func(ctx *router.Context) {
			ns, _ := orm.FromDB[nota](db).All()
			ctx.JSON(200, map[string]any{"total": len(ns), "notas": ns})
		}, ""),
	})

	c := NewClient(t, r)
	c.PostForm("/notas/", url.Values{"texto": {"Comprar pão"}}).AssertRedirect("/notas/")
	c.Get("/notas/").AssertOK().AssertSee("Comprar pão").AssertJSON("total", 1).AssertJSON("notas.0.Texto", "Comprar pão")
	c.PostForm("/notas/", url.Values{"texto": {"x"}}).AssertStatus(422).AssertSee("texto")
	c.WithoutCSRF().PostForm("/notas/", url.Values{"texto": {"abcd"}}).AssertForbidden()
}

func TestLoginAs(t *testing.T) {
	store := session.NewStore(time.Hour)
	r := router.New()
	router.Include(r, []router.URLPattern{router.Get("/eu/", func(ctx *router.Context) {
		s, ok := session.FromRequest(ctx.Request, store)
		if !ok {
			ctx.Writer.WriteHeader(401)
			return
		}
		v, _ := s.Get("username")
		ctx.Writer.Write([]byte(v.(string)))
	}, "")})
	c := NewClient(t, r)
	c.Get("/eu/").AssertUnauthorized()
	c.LoginAs(store, &auth.User{ID: 3, Username: "ana"}).Get("/eu/").AssertOK().AssertSee("ana")
}

func TestBoot(t *testing.T) {
	fw := Boot(t, nil)
	if fw.Log == nil || fw.Schedule == nil || fw.Storage == nil || fw.Queue == nil {
		t.Fatal("serviços não montados")
	}
	NewClient(t, fw.Router).Get("/health").AssertOK().AssertSee("ok")
}
