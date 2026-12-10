package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"kyrux/core/security/crypton"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrTokenExpired       = errors.New("token expired")
	ErrTokenRevoked       = errors.New("token revoked")
)

type Claims struct {
	UserID    string
	ExpiresAt time.Time
	JTI       string
	Version   string
}

// RevocationStore guarda os tokens revogados (jti) até expirarem. O padrão é
// em memória (local ao processo); com várias réplicas, use
// NewRedisRevocation para a revogação valer em todas e sobreviver a restarts.
type RevocationStore interface {
	Revoke(jti string, until time.Time) error
	IsRevoked(jti string) (bool, error)
}

// VersionFunc devolve a versão atual dos tokens de um usuário — mudar o
// valor invalida todos os tokens emitidos antes. O bootstrap usa uma
// impressão digital do hash da senha (UserTokenVersion): trocar a senha
// derruba os tokens antigos. Erro (ex: usuário não existe) invalida o token.
type VersionFunc func(userID string) (string, error)

type Authenticator struct {
	key     string // chave derivada de SECRET_KEY só para tokens (crypton.DeriveKey)
	revoked RevocationStore
	version VersionFunc
}

// New cria o autenticador de tokens. A chave de assinatura é derivada de
// secret com a finalidade "auth-token" — um token não serve como assinatura
// de cookie, CSRF ou URL, e vice-versa.
func New(secret string) *Authenticator {
	return &Authenticator{
		key:     crypton.DeriveKey(secret, "auth-token"),
		revoked: newMemoryRevocation(),
	}
}

// SetRevocationStore troca onde a revogação é guardada (ex: Redis).
func (a *Authenticator) SetRevocationStore(s RevocationStore) { a.revoked = s }

// SetVersionFunc liga a versão por usuário (ver VersionFunc).
func (a *Authenticator) SetVersionFunc(f VersionFunc) { a.version = f }

// GenerateToken cria um token assinado com userID, expiração, jti único e a
// versão atual do usuário. Formato interno: userID|expiresAt|jti|versão
func (a *Authenticator) GenerateToken(userID string, ttl time.Duration) (string, error) {
	if strings.Contains(userID, "|") {
		return "", ErrInvalidCredentials
	}
	jti, err := newJTI()
	if err != nil {
		return "", err
	}
	ver := ""
	if a.version != nil {
		if ver, err = a.version(userID); err != nil {
			return "", err
		}
	}
	exp := time.Now().Add(ttl)
	payload := userID + "|" + exp.Format(time.RFC3339) + "|" + jti + "|" + ver
	return crypton.Sign(payload, a.key)
}

// ValidateToken verifica assinatura, expiração, revogação e versão.
func (a *Authenticator) ValidateToken(token string) (*Claims, error) {
	payload, err := crypton.Verify(token, a.key)
	if err != nil {
		return nil, ErrInvalidCredentials
	}

	parts := strings.SplitN(payload, "|", 4)
	if len(parts) != 4 {
		return nil, ErrInvalidCredentials
	}
	userID, expStr, jti, ver := parts[0], parts[1], parts[2], parts[3]

	exp, err := time.Parse(time.RFC3339, expStr)
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	if time.Now().After(exp) {
		return nil, ErrTokenExpired
	}

	isRevoked, err := a.revoked.IsRevoked(jti)
	if err != nil {
		return nil, err // falha fechada: sem conseguir checar, não aceita
	}
	if isRevoked {
		return nil, ErrTokenRevoked
	}

	if a.version != nil {
		cur, err := a.version(userID)
		if err != nil || !hmac.Equal([]byte(cur), []byte(ver)) {
			return nil, ErrTokenRevoked
		}
	}

	return &Claims{UserID: userID, ExpiresAt: exp, JTI: jti, Version: ver}, nil
}

// RevokeToken invalida o token imediatamente. Chame no logout.
func (a *Authenticator) RevokeToken(claims *Claims) error {
	if claims == nil || claims.JTI == "" {
		return nil
	}
	return a.revoked.Revoke(claims.JTI, claims.ExpiresAt)
}

// TokenVersionOf devolve a versão de token derivada de um hash de senha: os
// primeiros bytes de HMAC(chave, hash). Trocar a senha muda o hash e,
// com ele, a versão — os tokens antigos deixam de valer.
func (a *Authenticator) TokenVersionOf(passwordHash string) string {
	m := hmac.New(sha256.New, []byte(a.key))
	m.Write([]byte("token-version|" + passwordHash))
	return hex.EncodeToString(m.Sum(nil)[:8])
}

func newJTI() (string, error) {
	b, err := crypton.RandomBytes(16)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ── revogação em memória ─────────────────────────────────────────────────────

type memoryRevocation struct {
	mu      sync.RWMutex
	revoked map[string]time.Time // jti → expiry
}

func newMemoryRevocation() *memoryRevocation {
	m := &memoryRevocation{revoked: map[string]time.Time{}}
	go m.gc()
	return m
}

func (m *memoryRevocation) Revoke(jti string, until time.Time) error {
	m.mu.Lock()
	m.revoked[jti] = until
	m.mu.Unlock()
	return nil
}

func (m *memoryRevocation) IsRevoked(jti string) (bool, error) {
	m.mu.RLock()
	_, ok := m.revoked[jti]
	m.mu.RUnlock()
	return ok, nil
}

// gc remove entradas expiradas do mapa de revogação periodicamente.
func (m *memoryRevocation) gc() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		m.mu.Lock()
		now := time.Now()
		for jti, exp := range m.revoked {
			if now.After(exp) {
				delete(m.revoked, jti)
			}
		}
		m.mu.Unlock()
	}
}

// ── revogação no Redis ───────────────────────────────────────────────────────

type redisRevocation struct{ rdb *redis.Client }

// NewRedisRevocation guarda a revogação no Redis (chave com TTL até o token
// expirar): vale em todas as réplicas e sobrevive a restarts.
func NewRedisRevocation(rdb *redis.Client) RevocationStore { return &redisRevocation{rdb: rdb} }

const revokedPrefix = "kyrux:revoked:"

func (r *redisRevocation) Revoke(jti string, until time.Time) error {
	ttl := time.Until(until)
	if ttl <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return r.rdb.Set(ctx, revokedPrefix+jti, "1", ttl).Err()
}

func (r *redisRevocation) IsRevoked(jti string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	n, err := r.rdb.Exists(ctx, revokedPrefix+jti).Result()
	return n > 0, err
}
