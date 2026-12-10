package crypton

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

var (
	ErrInvalidSignature = errors.New("invalid signature")
	ErrInvalidHash      = errors.New("invalid password hash format")
)

// Peppers: segredos globais aplicados antes do hash — definidos no
// bootstrap (SetPepper/SetPeppers). Nunca ficam no banco; protegem contra
// vazamento de hashes mesmo com acesso ao DB.
//
// Cada pepper tem um id, gravado dentro do hash (parâmetro "kid"), para que
// dê para trocar o pepper sem invalidar as senhas: o hash antigo continua
// verificável com o pepper antigo e, no próximo login, é refeito com o atual
// (ver NeedsRehash). Hashes sem "kid" (anteriores à rotação) usam o pepper
// de id "1" — o valor de PASSWORD_PEPPER.
var (
	peppers       = map[string]string{}
	currentPepper = ""
)

// LegacyKeyID é o id dado à chave única de PASSWORD_PEPPER e
// FIELD_ENCRYPTION_KEY, e o usado para dados gravados antes da rotação.
const LegacyKeyID = "1"

var reKeyID = regexp.MustCompile(`^[A-Za-z0-9]{1,16}$`)

// SetPepper define um único pepper (id "1"). Chamado no bootstrap com
// PASSWORD_PEPPER, antes de qualquer operação de senha.
func SetPepper(p string) {
	peppers = map[string]string{}
	currentPepper = ""
	if p != "" {
		peppers[LegacyKeyID] = p
		currentPepper = LegacyKeyID
	}
}

// SetPeppers define vários peppers no formato "id:pepper,id:pepper" — o
// primeiro é o atual (usado nos hashes novos); os outros só verificam hashes
// antigos. Ex: PASSWORD_PEPPERS="2:novo-segredo,1:segredo-antigo".
func SetPeppers(spec string) error {
	keys, first, err := parseKeySpec(spec)
	if err != nil {
		return fmt.Errorf("crypton: PASSWORD_PEPPERS: %w", err)
	}
	peppers, currentPepper = keys, first
	return nil
}

// parseKeySpec lê "id:valor,id:valor" e devolve o mapa e o primeiro id.
func parseKeySpec(spec string) (map[string]string, string, error) {
	out := map[string]string{}
	first := ""
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, val, ok := strings.Cut(part, ":")
		id, val = strings.TrimSpace(id), strings.TrimSpace(val)
		if !ok || !reKeyID.MatchString(id) || val == "" {
			return nil, "", fmt.Errorf("item inválido %q (formato id:valor, id com 1-16 letras/dígitos)", part)
		}
		if _, dup := out[id]; dup {
			return nil, "", fmt.Errorf("id repetido %q", id)
		}
		out[id] = val
		if first == "" {
			first = id
		}
	}
	if first == "" {
		return nil, "", errors.New("nenhuma chave")
	}
	return out, first, nil
}

// Parâmetros Argon2id — baseados nas recomendações OWASP (mínimo seguro).
const (
	argonMemory      = 64 * 1024 // 64 MB
	argonIterations  = 3
	argonParallelism = 4
	argonSaltLen     = 16
	argonKeyLen      = 32

	// Tetos aceitos ao VERIFICAR um hash (os parâmetros vêm do próprio hash).
	maxArgonMemory      = 512 * 1024 // 512 MB
	maxArgonIterations  = 10
	maxArgonParallelism = 16
)

// argonSem limita derivações Argon2id concorrentes. Cada derivação aloca
// 64 MB — sem teto, um flood de logins esgota a memória do processo (DoS).
// Com o semáforo, o pico fica em ~64 MB × min(NumCPU, 4); requisições
// excedentes aguardam na fila em vez de derrubar o servidor.
var argonSem = make(chan struct{}, min(runtime.NumCPU(), 4))

func argonKey(password, pepper string, salt []byte, iter, mem uint32, par uint8, keyLen uint32) []byte {
	argonSem <- struct{}{}
	defer func() { <-argonSem }()
	return argon2.IDKey([]byte(password+pepper), salt, iter, mem, par, keyLen)
}

// Hashed marca um valor que já é um hash Argon2id pronto. Num Update do ORM,
// uma coluna kyrux:"hash" recebe hash de todo valor string — só um
// crypton.Hashed é gravado como está. Assim um valor vindo de formulário que
// imite um hash ("$argon2id$...") nunca vira o hash da conta.
type Hashed string

// HashPassword gera um hash Argon2id no formato PHC:
// $argon2id$v=19$m=65536,t=3,p=4,kid=<pepper>$<salt-base64>$<hash-base64>
// O pepper atual (SetPepper/SetPeppers) é aplicado antes da derivação da
// chave, e o id dele vai no parâmetro kid.
func HashPassword(password string) (string, error) {
	salt, err := RandomBytes(argonSaltLen)
	if err != nil {
		return "", err
	}
	pep := peppers[currentPepper]
	hash := argonKey(password, pep, salt, argonIterations, argonMemory, argonParallelism, argonKeyLen)
	params := fmt.Sprintf("m=%d,t=%d,p=%d", argonMemory, argonIterations, argonParallelism)
	if currentPepper != "" {
		params += ",kid=" + currentPepper
	}
	encoded := fmt.Sprintf(
		"$argon2id$v=%d$%s$%s$%s",
		argon2.Version, params,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	)
	return encoded, nil
}

// argonParams são os parâmetros lidos de um hash PHC.
type argonParams struct {
	mem, iter  uint32
	par        uint8
	kid        string
	hasKid     bool
	salt, hash []byte
}

func parseHash(encoded string) (argonParams, bool) {
	var p argonParams
	parts := strings.Split(encoded, "$")
	// formato: ["", "argon2id", "v=19", "m=...,t=...,p=...[,kid=...]", "<salt>", "<hash>"]
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return p, false
	}
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return p, false
		}
		switch k {
		case "m", "t", "p":
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil {
				return p, false
			}
			switch k {
			case "m":
				p.mem = uint32(n)
			case "t":
				p.iter = uint32(n)
			case "p":
				if n > 255 {
					return p, false
				}
				p.par = uint8(n)
			}
		case "kid":
			if !reKeyID.MatchString(v) {
				return p, false
			}
			p.kid, p.hasKid = v, true
		default:
			return p, false
		}
	}
	// Os parâmetros vêm do próprio hash: sem teto, um hash adulterado no banco
	// (m=4GB, t=1000) travaria o servidor na verificação. Limites bem acima
	// de qualquer configuração legítima.
	if p.mem == 0 || p.mem > maxArgonMemory || p.iter == 0 || p.iter > maxArgonIterations || p.par == 0 || p.par > maxArgonParallelism {
		return p, false
	}
	var err error
	if p.salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil {
		return p, false
	}
	if p.hash, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil {
		return p, false
	}
	if len(p.hash) < 16 || len(p.hash) > 64 || len(p.salt) < 8 || len(p.salt) > 64 {
		return p, false
	}
	return p, true
}

// IsHash reporta se s é um hash Argon2id bem formado (no formato que
// CheckPassword aceita).
func IsHash(s string) bool {
	_, ok := parseHash(s)
	return ok
}

// CheckPassword verifica plain contra um hash Argon2id no formato PHC, com
// o pepper indicado no próprio hash (kid; sem kid, o pepper de id "1").
// A comparação é feita em tempo-constante para evitar timing attacks.
func CheckPassword(password, encoded string) bool {
	p, ok := parseHash(encoded)
	if !ok {
		return false
	}
	kid := LegacyKeyID
	if p.hasKid {
		kid = p.kid
	}
	pep, known := peppers[kid]
	if !known && len(peppers) > 0 {
		return false // pepper retirado da configuração
	}
	candidate := argonKey(password, pep, p.salt, p.iter, p.mem, p.par, uint32(len(p.hash)))
	return subtle.ConstantTimeCompare(candidate, p.hash) == 1
}

// NeedsRehash reporta se o hash foi feito com um pepper ou parâmetros
// diferentes dos atuais — o login (auth.Login) refaz o hash nesse caso,
// depois de conferir a senha, para a rotação acontecer sem reset de senha.
func NeedsRehash(encoded string) bool {
	p, ok := parseHash(encoded)
	if !ok {
		return false
	}
	if p.mem != argonMemory || p.iter != argonIterations || p.par != argonParallelism || len(p.hash) != argonKeyLen {
		return true
	}
	kid := ""
	if p.hasKid {
		kid = p.kid
	}
	return kid != currentPepper
}

// DeriveKey deriva de secret uma chave própria para cada finalidade
// (HMAC-SHA256(secret, "kyrux:"+purpose)) — separação de chaves: um token
// de API não serve como assinatura de URL, cookie ou CSRF, e vice-versa,
// mesmo que todos venham do mesmo SECRET_KEY.
func DeriveKey(secret, purpose string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("kyrux:" + purpose))
	return string(mac.Sum(nil))
}

func Sign(payload, secret string) (string, error) {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return encoded + "." + sig, nil
}

func Verify(token, secret string) (string, error) {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return "", ErrInvalidSignature
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", ErrInvalidSignature
	}

	// Computa o MAC esperado diretamente e compara em tempo-constante,
	// evitando timing attacks na verificação da assinatura.
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expectedSig := mac.Sum(nil)

	submittedSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(expectedSig, submittedSig) {
		return "", ErrInvalidSignature
	}

	return string(payload), nil
}

func RandomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

// Chaves de criptografia de campo (kyrux:"encrypt"). Cada chave tem um id,
// gravado no texto cifrado ("$enc$<id>$<base64>"), para permitir rotação:
// os dados antigos continuam legíveis com a chave antiga, e o comando
// "rotatekeys" (ou Reencrypt) os regrava com a chave atual.
//
// Texto cifrado sem id ("$enc$<base64>", anterior à rotação) foi feito com
// FIELD_ENCRYPTION_KEY, que corresponde ao id "1".
var (
	encKeys    = map[string][]byte{}
	currentEnc = ""
)

// SetEncryptionKey define uma única chave (id "1") a partir de key (qualquer
// tamanho; a chave AES-256 é o SHA-256 dela). Chamado uma vez no bootstrap.
//
// Chave vazia deixa a criptografia DESATIVADA (fail-closed): Encrypt/Decrypt
// passam a retornar erro em vez de derivar uma chave de string vazia — o que
// seria um segredo público (SHA-256 de "") e cifraria dados com chave conhecida.
func SetEncryptionKey(key string) {
	encKeys = map[string][]byte{}
	currentEnc = ""
	if key == "" {
		return
	}
	h := sha256.Sum256([]byte(key))
	encKeys[LegacyKeyID] = h[:]
	currentEnc = LegacyKeyID
}

// SetEncryptionKeys define várias chaves no formato "id:chave,id:chave" — a
// primeira cifra os dados novos; as demais só decifram dados antigos.
// Ex: FIELD_ENCRYPTION_KEYS="2:chave-nova,1:chave-antiga".
func SetEncryptionKeys(spec string) error {
	keys, first, err := parseKeySpec(spec)
	if err != nil {
		return fmt.Errorf("crypton: FIELD_ENCRYPTION_KEYS: %w", err)
	}
	encKeys = map[string][]byte{}
	for id, k := range keys {
		h := sha256.Sum256([]byte(k))
		encKeys[id] = h[:]
	}
	currentEnc = first
	return nil
}

// HasEncryptionKey informa se há chave de criptografia configurada.
// O bootstrap usa isto para avisar quando FIELD_ENCRYPTION_KEY falta em produção.
func HasEncryptionKey() bool { return currentEnc != "" }

// CurrentEncryptionKeyID devolve o id da chave usada para cifrar ("" se não há).
func CurrentEncryptionKeyID() string { return currentEnc }

const encPrefix = "$enc$"

var errNoKey = errors.New("crypton: chave de criptografia não definida — chame SetEncryptionKey no bootstrap")

func gcmFor(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt cifra plaintext com AES-256-GCM e a chave atual e devolve
// "$enc$<id>$<base64>". Se o valor já tiver o prefixo, retorna sem
// modificar (idempotente).
func Encrypt(plaintext string) (string, error) {
	if strings.HasPrefix(plaintext, encPrefix) {
		return plaintext, nil
	}
	if currentEnc == "" {
		return "", errNoKey
	}
	gcm, err := gcmFor(encKeys[currentEnc])
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefix + currentEnc + "$" + base64.StdEncoding.EncodeToString(ct), nil
}

// splitCiphertext separa o id da chave e o base64 ("" no formato antigo).
func splitCiphertext(ciphertext string) (id, b64 string) {
	rest := strings.TrimPrefix(ciphertext, encPrefix)
	if i := strings.IndexByte(rest, '$'); i > 0 && reKeyID.MatchString(rest[:i]) {
		return rest[:i], rest[i+1:]
	}
	return "", rest
}

// Decrypt decifra um valor produzido por Encrypt, com a chave indicada no
// próprio valor. Se o valor não tiver o prefixo "$enc$", é devolvido sem
// alteração.
func Decrypt(ciphertext string) (string, error) {
	if !strings.HasPrefix(ciphertext, encPrefix) {
		return ciphertext, nil
	}
	if len(encKeys) == 0 {
		return "", errNoKey
	}
	id, b64 := splitCiphertext(ciphertext)
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", fmt.Errorf("crypton: decrypt base64: %w", err)
	}
	if id == "" {
		id = LegacyKeyID
	}
	key, ok := encKeys[id]
	if !ok {
		return "", fmt.Errorf("crypton: decrypt: chave %q não está configurada (FIELD_ENCRYPTION_KEYS)", id)
	}
	gcm, err := gcmFor(key)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("crypton: ciphertext muito curto")
	}
	nonce, ct := data[:gcm.NonceSize()], data[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", fmt.Errorf("crypton: decrypt: %w", err)
	}
	return string(plain), nil
}

// NeedsReencrypt reporta se o valor cifrado usa uma chave diferente da atual
// (ou o formato antigo, sem id).
func NeedsReencrypt(ciphertext string) bool {
	if !strings.HasPrefix(ciphertext, encPrefix) || currentEnc == "" {
		return false
	}
	id, _ := splitCiphertext(ciphertext)
	return id != currentEnc
}

// Reencrypt decifra o valor e cifra de novo com a chave atual. Valores já na
// chave atual (ou não cifrados) voltam sem alteração.
func Reencrypt(ciphertext string) (string, error) {
	if !NeedsReencrypt(ciphertext) {
		return ciphertext, nil
	}
	plain, err := Decrypt(ciphertext)
	if err != nil {
		return "", err
	}
	return Encrypt(plain)
}
