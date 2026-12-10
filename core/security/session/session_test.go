package session

import (
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestSessoesExpiradasNaoOcupamVaga(t *testing.T) {
	s := NewStore(time.Hour)
	s.SetLimits(10, 5)
	s.SetAnonLimit(10)
	for i := 0; i < 10; i++ {
		sess, err := s.New()
		if err != nil {
			t.Fatal(err)
		}
		sess.Expires = time.Now().Add(-time.Second) // já expirou
	}
	if _, err := s.New(); err != nil {
		t.Fatalf("store cheio só de expiradas deveria podar e aceitar: %v", err)
	}
}

func TestTetoAnonimoSeparado(t *testing.T) {
	s := NewStore(time.Hour)
	s.SetLimits(10, 5) // anônimas: 5
	for i := 0; i < 5; i++ {
		if _, err := s.New(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.New(); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("sexta anônima deveria ser recusada, veio %v", err)
	}
	if _, err := s.NewForKey("user:1"); err != nil {
		t.Fatalf("sessão de login deveria ter vaga reservada: %v", err)
	}
}

func TestLimitePorUsuarioDerrubaAMaisAntiga(t *testing.T) {
	s := NewStore(time.Hour)
	s.SetLimits(100, 2)
	a, _ := s.NewForKey("user:1")
	b, _ := s.NewForKey("user:1")
	c, err := s.NewForKey("user:1")
	if err != nil {
		t.Fatalf("terceiro login não pode ser bloqueado: %v", err)
	}
	if _, ok := s.Get(a.ID); ok {
		t.Error("a sessão mais antiga deveria ter sido encerrada")
	}
	for _, x := range []*Session{b, c} {
		if _, ok := s.Get(x.ID); !ok {
			t.Error("sessões recentes deveriam continuar")
		}
	}
}

func newRedisStore(t *testing.T) (*Store, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return NewStoreWithRedis(time.Hour, rdb), mr
}

type carrinho struct{ Itens []string }

func TestRedisCompartilhaEntreInstancias(t *testing.T) {
	RegisterType(&carrinho{})
	a, mr := newRedisStore(t)
	rdb2 := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb2.Close()
	b := NewStoreWithRedis(time.Hour, rdb2) // "outra réplica"

	sess, err := a.NewForKey("user:9")
	if err != nil {
		t.Fatal(err)
	}
	sess.Set("user_id", int64(9))
	sess.Set("carrinho", &carrinho{Itens: []string{"x"}})

	got, ok := b.Get(sess.ID)
	if !ok {
		t.Fatal("sessão criada numa réplica deveria valer na outra")
	}
	if v, _ := got.Get("user_id"); v != int64(9) {
		t.Errorf("user_id = %#v (o tipo int64 precisa sobreviver)", v)
	}
	if v, _ := got.Get("carrinho"); v == nil || len(v.(*carrinho).Itens) != 1 {
		t.Errorf("carrinho = %#v", v)
	}

	b.Delete(sess.ID)
	if _, ok := a.Get(sess.ID); ok {
		t.Error("logout numa réplica deveria valer na outra")
	}
}

func TestRedisExpiraPeloTTL(t *testing.T) {
	s, mr := newRedisStore(t)
	sess, _ := s.New()
	mr.FastForward(2 * time.Hour)
	if _, ok := s.Get(sess.ID); ok {
		t.Error("sessão deveria expirar no Redis")
	}
}

func TestRedisLimitePorUsuario(t *testing.T) {
	s, _ := newRedisStore(t)
	s.SetLimits(100, 2)
	a, _ := s.NewForKey("user:1")
	time.Sleep(1100 * time.Millisecond) // expiração em segundos: separa a ordem
	s.NewForKey("user:1")
	s.NewForKey("user:1")
	if _, ok := s.Get(a.ID); ok {
		t.Error("a sessão mais antiga deveria ter sido encerrada no Redis")
	}
}
