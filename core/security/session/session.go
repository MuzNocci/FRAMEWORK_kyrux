package session

import (
	"encoding/hex"
	"errors"
	"kyrux/core/security/crypton"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultMaxTotal  = 10_000
	DefaultMaxPerKey = 20
	// DefaultAnonShare é a fração de DefaultMaxTotal que sessões anônimas
	// (sem usuário) podem ocupar. O resto fica reservado para sessões de
	// login, então um flood de visitantes anônimos (ex: pedidos de imagem de
	// captcha) nunca impede ninguém de entrar.
	DefaultAnonShare = 0.5
	// maxGCInterval é o intervalo máximo da limpeza de sessões expiradas.
	maxGCInterval = time.Minute
)

var (
	ErrStoreFull    = errors.New("session: limite global de sessões atingido")
	ErrKeyLimitFull = errors.New("session: limite de sessões por usuário atingido")
)

type Session struct {
	ID      string
	UserKey string
	// Values não é seguro para acesso concorrente direto — duas requisições
	// paralelas da mesma sessão causam data race. Prefira Get/Set/Delete,
	// que também gravam no backend (Redis) quando ele não é a memória.
	Values  map[string]any
	Expires time.Time
	mu      sync.RWMutex
	store   *Store
}

// Get lê um valor da sessão com lock — seguro para requisições paralelas.
func (s *Session) Get(key string) (any, bool) {
	s.mu.RLock()
	v, ok := s.Values[key]
	s.mu.RUnlock()
	return v, ok
}

// Set grava um valor na sessão com lock — seguro para requisições paralelas.
// Com backend Redis, o valor precisa ser codificável em gob (tipos básicos já
// são; structs próprios precisam de session.RegisterType).
func (s *Session) Set(key string, value any) {
	s.mu.Lock()
	s.Values[key] = value
	s.mu.Unlock()
	s.persist()
}

// Delete remove um valor da sessão com lock.
func (s *Session) Delete(key string) {
	s.mu.Lock()
	delete(s.Values, key)
	s.mu.Unlock()
	s.persist()
}

func (s *Session) persist() {
	if s.store == nil || s.store.backend == nil {
		return
	}
	if err := s.store.backend.save(s); err != nil {
		log.Printf("session: falha ao gravar sessão: %v", err)
	}
}

// backend guarda sessões fora do processo (Redis). nil = memória.
type backend interface {
	save(s *Session) error
	load(id string) (*Session, bool, error)
	delete(id string) error
	// addToKey liga a sessão à chave do usuário e devolve os ids que
	// excedem maxPerKey (mais antigos primeiro), para remoção.
	addToKey(key, id string, expires time.Time, maxPerKey int) ([]string, error)
	removeFromKey(key, id string) error
	// idsForKey devolve os ids de sessão ligados à chave do usuário.
	idsForKey(key string) ([]string, error)
}

type Store struct {
	mu        sync.RWMutex
	sessions  map[string]*Session
	byKey     map[string][]string
	anon      int // sessões sem UserKey no mapa
	ttl       time.Duration
	maxTotal  int
	maxAnon   int
	maxPerKey int
	backend   backend
}

// NewStore cria um store de sessões em memória (local ao processo: um
// restart desloga todos e cada réplica tem as suas). Para várias réplicas,
// use NewRedisStore (SESSION_DRIVER=redis).
func NewStore(ttl time.Duration) *Store {
	s := &Store{
		sessions:  make(map[string]*Session),
		byKey:     make(map[string][]string),
		ttl:       ttl,
		maxTotal:  DefaultMaxTotal,
		maxAnon:   int(DefaultMaxTotal * DefaultAnonShare),
		maxPerKey: DefaultMaxPerKey,
	}
	go s.gc()
	return s
}

// SetLimits permite ajustar os limites após a criação (ex: via config).
// O teto de sessões anônimas acompanha maxTotal (DefaultAnonShare).
func (s *Store) SetLimits(maxTotal, maxPerKey int) {
	s.mu.Lock()
	s.maxTotal = maxTotal
	s.maxAnon = int(float64(maxTotal) * DefaultAnonShare)
	s.maxPerKey = maxPerKey
	s.mu.Unlock()
}

// SetAnonLimit ajusta o teto de sessões anônimas (sem usuário).
func (s *Store) SetAnonLimit(n int) {
	s.mu.Lock()
	s.maxAnon = n
	s.mu.Unlock()
}

// TTL devolve a validade das sessões.
func (s *Store) TTL() time.Duration { return s.ttl }

// New cria uma sessão sem vínculo a um usuário específico (anônima). Conta
// no teto de sessões anônimas, separado do das sessões de login.
func (s *Store) New() (*Session, error) {
	return s.newSession("")
}

// NewForKey cria uma sessão vinculada a uma chave opaca (user ID, etc.).
// Ao passar do limite por chave, a sessão mais antiga daquela chave é
// encerrada — um usuário com sessões demais nunca fica impedido de entrar.
func (s *Store) NewForKey(userKey string) (*Session, error) {
	return s.newSession(userKey)
}

func newID() (string, error) {
	b, err := crypton.RandomBytes(32)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Store) newSession(userKey string) (*Session, error) {
	id, err := newID()
	if err != nil {
		return nil, err
	}
	sess := &Session{
		ID:      id,
		UserKey: userKey,
		Values:  make(map[string]any),
		Expires: time.Now().Add(s.ttl),
		store:   s,
	}

	if s.backend != nil {
		if err := s.backend.save(sess); err != nil {
			return nil, err
		}
		if userKey != "" {
			excess, err := s.backend.addToKey(userKey, id, sess.Expires, s.maxPerKey)
			if err != nil {
				return nil, err
			}
			for _, old := range excess {
				_ = s.backend.delete(old)
			}
		}
		return sess, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.sessions) >= s.maxTotal || (userKey == "" && s.anon >= s.maxAnon) {
		// Sessões expiradas ainda no mapa não podem ocupar vaga: poda antes
		// de recusar.
		s.pruneExpiredLocked()
	}
	if userKey == "" && s.anon >= s.maxAnon {
		return nil, ErrStoreFull
	}
	if len(s.sessions) >= s.maxTotal {
		return nil, ErrStoreFull
	}
	if userKey != "" {
		s.pruneKeyExpired(userKey)
		for len(s.byKey[userKey]) >= s.maxPerKey && len(s.byKey[userKey]) > 0 {
			oldest := s.byKey[userKey][0]
			s.deleteLocked(oldest)
		}
	}

	s.sessions[id] = sess
	if userKey != "" {
		s.byKey[userKey] = append(s.byKey[userKey], id)
	} else {
		s.anon++
	}
	return sess, nil
}

func (s *Store) Get(id string) (*Session, bool) {
	if s.backend != nil {
		sess, ok, err := s.backend.load(id)
		if err != nil {
			log.Printf("session: falha ao ler sessão: %v", err)
			return nil, false
		}
		if !ok || time.Now().After(sess.Expires) {
			return nil, false
		}
		sess.store = s
		return sess, true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[id]
	if !ok || time.Now().After(sess.Expires) {
		return nil, false
	}
	return sess, true
}

func (s *Store) Delete(id string) {
	if s.backend != nil {
		if sess, ok, _ := s.backend.load(id); ok && sess.UserKey != "" {
			_ = s.backend.removeFromKey(sess.UserKey, id)
		}
		if err := s.backend.delete(id); err != nil {
			log.Printf("session: falha ao apagar sessão: %v", err)
		}
		return
	}
	s.mu.Lock()
	s.deleteLocked(id)
	s.mu.Unlock()
}

// DeleteForKey encerra todas as sessões ligadas à chave do usuário
// ("user:<id>", a mesma de NewForKey) — use depois de trocar a senha, para
// derrubar logins abertos em outros dispositivos. Devolve quantas apagou.
func (s *Store) DeleteForKey(userKey string) int {
	if userKey == "" {
		return 0
	}
	if s.backend != nil {
		ids, err := s.backend.idsForKey(userKey)
		if err != nil {
			log.Printf("session: falha ao listar sessões de %s: %v", userKey, err)
			return 0
		}
		for _, id := range ids {
			s.Delete(id)
		}
		return len(ids)
	}
	s.mu.Lock()
	ids := append([]string(nil), s.byKey[userKey]...)
	for _, id := range ids {
		s.deleteLocked(id)
	}
	s.mu.Unlock()
	return len(ids)
}

// Count devolve quantas sessões há no store em memória (total e anônimas).
// Com backend Redis, devolve zeros (o Redis expira as chaves sozinho).
func (s *Store) Count() (total, anon int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.sessions), s.anon
}

func (s *Store) deleteLocked(id string) {
	sess, ok := s.sessions[id]
	if !ok {
		return
	}
	if sess.UserKey != "" {
		s.removeFromKey(sess.UserKey, id)
	} else {
		s.anon--
	}
	delete(s.sessions, id)
}

// pruneKeyExpired remove IDs expirados do slice de uma chave (deve ser chamado com lock).
func (s *Store) pruneKeyExpired(key string) {
	ids := s.byKey[key]
	alive := ids[:0]
	now := time.Now()
	for _, id := range ids {
		if sess, ok := s.sessions[id]; ok && !now.After(sess.Expires) {
			alive = append(alive, id)
		} else if ok {
			delete(s.sessions, id)
		}
	}
	if len(alive) == 0 {
		delete(s.byKey, key)
	} else {
		s.byKey[key] = alive
	}
}

func (s *Store) removeFromKey(key, id string) {
	ids := s.byKey[key]
	for i, v := range ids {
		if v == id {
			s.byKey[key] = append(ids[:i], ids[i+1:]...)
			break
		}
	}
	if len(s.byKey[key]) == 0 {
		delete(s.byKey, key)
	}
}

// pruneExpiredLocked remove todas as sessões expiradas (com lock).
func (s *Store) pruneExpiredLocked() {
	now := time.Now()
	for id, sess := range s.sessions {
		if now.After(sess.Expires) {
			s.deleteLocked(id)
		}
	}
}

func (s *Store) gc() {
	interval := min(s.ttl, maxGCInterval)
	if interval <= 0 {
		interval = maxGCInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		s.mu.Lock()
		s.pruneExpiredLocked()
		s.mu.Unlock()
	}
}

// CookieName usa o prefixo __Host- quando o cookie sempre viaja com Secure
// (produção) — o prefixo exige Secure sempre ligado, Path=/ e nenhum
// atributo Domain, e os dois últimos já são garantidos em SetCookie/Logout
// abaixo. Trava o navegador contra um cookie kyrux_session de mesmo nome
// injetado por um subdomínio ou por HTTP puro — mesma hardening já aplicada
// ao cookie CSRF (ver core/security/csrf), e mais crítica aqui: este é o
// próprio token de autenticação. Em dev (secureDefault=false) o prefixo é
// omitido pelo mesmo motivo do CSRF: __Host- sem Secure é recusado
// silenciosamente pelo navegador, o que derrubaria login local em HTTP puro.
func CookieName() string {
	if secureDefault.Load() {
		return "__Host-kyrux_session"
	}
	return "kyrux_session"
}

// secureDefault força a flag Secure nos cookies de sessão. Definido pelo
// bootstrap com !debug — não dependa de r.TLS: atrás de proxy reverso
// (TLS terminado no nginx/Caddy) r.TLS é sempre nil, mesmo em produção.
var secureDefault atomic.Bool

// SetSecureDefault define se cookies de sessão levam Secure por padrão.
// Chamado no bootstrap; em produção deve ser true.
func SetSecureDefault(v bool) { secureDefault.Store(v) }

// SecureDefault expõe o valor atual pra outros cookies da aplicação (ex.:
// locale, admin logout) que precisam da mesma regra Secure sem duplicar a
// leitura da config de debug.
func SecureDefault() bool { return secureDefault.Load() }

// SetCookie define o cookie de sessão com as flags de segurança corretas.
// A flag Secure efetiva é secure OU o padrão do bootstrap (SetSecureDefault) —
// assim `session.SetCookie(w, id, r.TLS != nil)` continua correto atrás de proxy.
func SetCookie(w http.ResponseWriter, sessionID string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName(),
		Value:    sessionID,
		HttpOnly: true,
		Secure:   secure || secureDefault.Load(),
		SameSite: http.SameSiteStrictMode,
		Path:     "/",
	})
}

func FromRequest(r *http.Request, store *Store) (*Session, bool) {
	cookie, err := r.Cookie(CookieName())
	if err != nil {
		return nil, false
	}
	return store.Get(cookie.Value)
}
