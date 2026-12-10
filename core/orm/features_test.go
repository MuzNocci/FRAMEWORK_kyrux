package orm

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"testing"
	"time"
)

// ── soft delete ───────────────────────────────────────────────────────────────

type Artigo struct {
	ID        int64 `kyrux:"pk"`
	Titulo    string
	DeletedAt *time.Time `kyrux:"softdelete"`
}

func TestSoftDelete(t *testing.T) {
	db := openFileDB(t)
	db.Exec(`CREATE TABLE artigos (id INTEGER PRIMARY KEY, titulo TEXT, deleted_at TIMESTAMP)`)
	for _, n := range []string{"a", "b", "c"} {
		if err := Create(db, &Artigo{Titulo: n}); err != nil {
			t.Fatal(err)
		}
	}
	if err := FromDB[Artigo](db).Where("titulo = ?", "b").Delete(); err != nil {
		t.Fatal(err)
	}
	n, _ := FromDB[Artigo](db).Count()
	if n != 2 {
		t.Fatalf("count sem apagados = %d, quer 2", n)
	}
	// OR do usuário não pode furar o filtro do soft delete
	n, _ = FromDB[Artigo](db).Where("titulo = ?", "a").OrWhere("titulo = ?", "b").Count()
	if n != 1 {
		t.Fatalf("OR furou o soft delete: %d", n)
	}
	if n, _ = FromDB[Artigo](db).WithTrashed().Count(); n != 3 {
		t.Fatalf("WithTrashed = %d", n)
	}
	only, _ := FromDB[Artigo](db).OnlyTrashed().All()
	if len(only) != 1 || only[0].Titulo != "b" || !Trashed(only[0]) {
		t.Fatalf("OnlyTrashed = %+v", only)
	}
	if err := FromDB[Artigo](db).Where("titulo = ?", "b").Restore(); err != nil {
		t.Fatal(err)
	}
	if n, _ = FromDB[Artigo](db).Count(); n != 3 {
		t.Fatalf("após restore = %d", n)
	}

	a, _ := FromDB[Artigo](db).Where("titulo = ?", "c").First()
	if err := DeleteModel(db, a); err != nil {
		t.Fatal(err)
	}
	if !Trashed(a) {
		t.Fatal("DeleteModel não preencheu DeletedAt")
	}
	if err := FromDB[Artigo](db).WithTrashed().Where("titulo = ?", "c").ForceDelete(); err != nil {
		t.Fatal(err)
	}
	if n, _ = FromDB[Artigo](db).WithTrashed().Count(); n != 2 {
		t.Fatalf("após force delete = %d", n)
	}
}

func TestSoftDeleteTipoInvalidoPanic(t *testing.T) {
	type Ruim struct {
		ID        int64  `kyrux:"pk"`
		DeletedAt string `kyrux:"softdelete"`
	}
	defer func() {
		if recover() == nil {
			t.Fatal("softdelete em string deveria dar panic")
		}
	}()
	MetaOf[Ruim]()
}

// ── muitos-para-muitos e polimórfica ──────────────────────────────────────────

type Tag struct {
	ID   int64 `kyrux:"pk"`
	Nome string
}

type Comentario struct {
	ID              int64 `kyrux:"pk"`
	Texto           string
	CommentableType string
	CommentableID   int64
}

type Post struct {
	ID          int64 `kyrux:"pk"`
	Titulo      string
	Tags        []Tag        `kyrux:"m2m:post_tags"`
	Comentarios []Comentario `kyrux:"morph:commentable"`
}

type Video struct {
	ID          int64        `kyrux:"pk"`
	Comentarios []Comentario `kyrux:"morph:commentable"`
}

func TestManyToManyEMorph(t *testing.T) {
	db := openFileDB(t)
	for _, ddl := range []string{
		`CREATE TABLE posts (id INTEGER PRIMARY KEY, titulo TEXT)`,
		`CREATE TABLE tags (id INTEGER PRIMARY KEY, nome TEXT)`,
		`CREATE TABLE post_tags (post_id INTEGER, tag_id INTEGER, PRIMARY KEY (post_id, tag_id))`,
		`CREATE TABLE comentarios (id INTEGER PRIMARY KEY, texto TEXT, commentable_type TEXT, commentable_id INTEGER)`,
		`CREATE TABLE videos (id INTEGER PRIMARY KEY)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	p1, p2 := &Post{Titulo: "um"}, &Post{Titulo: "dois"}
	Create(db, p1)
	Create(db, p2)
	var tags []*Tag
	for _, n := range []string{"go", "sql", "web"} {
		tg := &Tag{Nome: n}
		Create(db, tg)
		tags = append(tags, tg)
	}
	if err := Relate(db, p1, "Tags").Attach(tags[0].ID, tags[1].ID, tags[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := Relate(db, p2, "Tags").Attach(tags[2].ID); err != nil {
		t.Fatal(err)
	}
	if err := Relate(db, p1, "Tags").Sync(tags[1].ID, tags[2].ID); err != nil {
		t.Fatal(err)
	}

	v := &Video{}
	Create(db, v)
	Create(db, &Comentario{Texto: "c1", CommentableType: MorphType[Post](), CommentableID: p1.ID})
	Create(db, &Comentario{Texto: "c2", CommentableType: MorphType[Post](), CommentableID: p1.ID})
	Create(db, &Comentario{Texto: "cv", CommentableType: MorphType[Video](), CommentableID: v.ID})
	// mesmo id, outro tipo: não pode aparecer no post 1
	Create(db, &Comentario{Texto: "outro", CommentableType: "videos", CommentableID: p1.ID})

	posts, err := FromDB[Post](db).With("Tags", "Comentarios").OrderBy("id").All()
	if err != nil {
		t.Fatal(err)
	}
	names := func(ts []Tag) []string {
		var out []string
		for _, x := range ts {
			out = append(out, x.Nome)
		}
		sort.Strings(out)
		return out
	}
	if got := names(posts[0].Tags); len(got) != 2 || got[0] != "sql" || got[1] != "web" {
		t.Fatalf("tags do post 1 = %v", got)
	}
	if got := names(posts[1].Tags); len(got) != 1 || got[0] != "web" {
		t.Fatalf("tags do post 2 = %v", got)
	}
	if len(posts[0].Comentarios) != 2 || len(posts[1].Comentarios) != 0 {
		t.Fatalf("comentários morph: %d / %d", len(posts[0].Comentarios), len(posts[1].Comentarios))
	}
	if err := Relate(db, p1, "Tags").Detach(); err != nil {
		t.Fatal(err)
	}
	ids, _ := Relate(db, p1, "Tags").IDs()
	if len(ids) != 0 {
		t.Fatalf("detach total deixou %v", ids)
	}
	if err := Relate(db, p1, "Comentarios").Attach(1); err == nil {
		t.Fatal("Relate em relação que não é m2m deveria falhar")
	}
}

// ── eventos ───────────────────────────────────────────────────────────────────

type Pedido struct {
	ID     int64 `kyrux:"pk"`
	Status string
	log    []string
}

func (p *Pedido) BeforeCreate(context.Context) error {
	if p.Status == "" {
		p.Status = "novo"
	}
	p.log = append(p.log, "model:before-create")
	return nil
}

func TestEventosDeModel(t *testing.T) {
	db := openFileDB(t)
	db.Exec(`CREATE TABLE pedidos (id INTEGER PRIMARY KEY, status TEXT)`)
	t.Cleanup(ClearHooks[Pedido])
	var seq []string
	On(Hooks[Pedido]{
		Creating: func(_ context.Context, p *Pedido) error { seq = append(seq, "creating:"+p.Status); return nil },
		Created:  func(_ context.Context, p *Pedido) error { seq = append(seq, "created"); return nil },
		Updating: func(_ context.Context, p *Pedido) error {
			if p.Status == "bloqueado" {
				return errors.New("status bloqueado")
			}
			seq = append(seq, "updating")
			return nil
		},
		Updated: func(_ context.Context, p *Pedido) error { seq = append(seq, "updated"); return nil },
		Deleted: func(_ context.Context, p *Pedido) error { seq = append(seq, "deleted"); return nil },
	})
	p := &Pedido{}
	if err := Create(db, p); err != nil {
		t.Fatal(err)
	}
	if p.Status != "novo" || len(p.log) != 1 {
		t.Fatalf("BeforeCreate do model não rodou: %+v", p)
	}
	p.Status = "pago"
	if err := Save(db, p); err != nil {
		t.Fatal(err)
	}
	p.Status = "bloqueado"
	if err := Save(db, p); err == nil {
		t.Fatal("erro no Updating deveria cancelar o Save")
	}
	var st string
	db.QueryRow(`SELECT status FROM pedidos WHERE id = ?`, p.ID).Scan(&st)
	if st != "pago" {
		t.Fatalf("Save cancelado gravou mesmo assim: %q", st)
	}
	if err := DeleteModel(db, p); err != nil {
		t.Fatal(err)
	}
	want := []string{"creating:novo", "created", "updating", "updated", "deleted"}
	if len(seq) != len(want) {
		t.Fatalf("sequência = %v", seq)
	}
	for i := range want {
		if seq[i] != want[i] {
			t.Fatalf("sequência = %v, quer %v", seq, want)
		}
	}
	if err := db.QueryRow(`SELECT status FROM pedidos WHERE id = ?`, p.ID).Scan(&st); err != sql.ErrNoRows {
		t.Fatalf("DeleteModel não apagou: %v", err)
	}
}
