package crypton

import (
	"strings"
	"testing"
)

// TestEncryptFailClosedSemChave garante que sem chave configurada a
// criptografia FALHA em vez de derivar uma chave de string vazia (que seria
// um segredo público — SHA-256 de "").
func TestEncryptFailClosedSemChave(t *testing.T) {
	SetEncryptionKey("") // desativa
	if HasEncryptionKey() {
		t.Fatal("chave vazia não deveria contar como configurada")
	}
	if _, err := Encrypt("segredo"); err == nil {
		t.Error("Encrypt sem chave deveria retornar erro (fail-closed)")
	}
	if _, err := Decrypt("$enc$abc"); err == nil {
		t.Error("Decrypt sem chave deveria retornar erro")
	}
}

func TestEncryptRoundTrip(t *testing.T) {
	SetEncryptionKey("uma-chave-forte-de-teste-32bytes!!")
	defer SetEncryptionKey("")

	plain := "CPF: 123.456.789-00"
	enc, err := Encrypt(plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !strings.HasPrefix(enc, encPrefix) {
		t.Errorf("cifra deveria ter prefixo %q", encPrefix)
	}
	if enc == plain || strings.Contains(enc, "123.456") {
		t.Error("texto claro não deveria aparecer na cifra")
	}
	dec, err := Decrypt(enc)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if dec != plain {
		t.Errorf("round-trip falhou: %q != %q", dec, plain)
	}
}

func TestEncryptIdempotente(t *testing.T) {
	SetEncryptionKey("uma-chave-forte-de-teste-32bytes!!")
	defer SetEncryptionKey("")
	enc, _ := Encrypt("x")
	again, err := Encrypt(enc) // já cifrado
	if err != nil || again != enc {
		t.Errorf("Encrypt deveria ser idempotente sobre valor já cifrado")
	}
}

func TestCheckPasswordRecusaParametrosAbusivos(t *testing.T) {
	// Hash adulterado pedindo 4 GB de memória: deve ser recusado sem derivar.
	h := "$argon2id$v=19$m=4194304,t=1000,p=4$c2FsdHNhbHRzYWx0c2FsdA$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g"
	if CheckPassword("x", h) {
		t.Fatal("hash com parâmetros fora do teto não pode ser aceito")
	}
}

func TestRotacaoDeChaveDeCampo(t *testing.T) {
	SetEncryptionKey("chave-antiga-de-teste-1234567890")
	antigo, _ := Encrypt("dado")
	if !strings.HasPrefix(antigo, "$enc$1$") {
		t.Fatalf("formato novo deveria levar o id da chave: %q", antigo)
	}
	if err := SetEncryptionKeys("2:chave-nova-de-teste-0987654321,1:chave-antiga-de-teste-1234567890"); err != nil {
		t.Fatal(err)
	}
	defer SetEncryptionKey("")
	if got, err := Decrypt(antigo); err != nil || got != "dado" {
		t.Fatalf("dado da chave antiga deveria continuar legível: %q %v", got, err)
	}
	if !NeedsReencrypt(antigo) {
		t.Fatal("dado da chave antiga deveria precisar de recifragem")
	}
	novo, err := Reencrypt(antigo)
	if err != nil || !strings.HasPrefix(novo, "$enc$2$") || NeedsReencrypt(novo) {
		t.Fatalf("reencrypt: %q %v", novo, err)
	}
	if got, _ := Decrypt(novo); got != "dado" {
		t.Fatalf("round-trip após rotação: %q", got)
	}
}

func TestFormatoLegadoSemIdUsaChave1(t *testing.T) {
	SetEncryptionKey("chave-legada-de-teste-1234567890")
	defer SetEncryptionKey("")
	novo, _ := Encrypt("x")
	legado := "$enc$" + strings.TrimPrefix(novo, "$enc$1$") // como era gravado antes
	if got, err := Decrypt(legado); err != nil || got != "x" {
		t.Fatalf("formato antigo (sem id) deveria decifrar com a chave 1: %q %v", got, err)
	}
	if !NeedsReencrypt(legado) {
		t.Fatal("formato antigo deveria precisar de recifragem")
	}
}

func TestRotacaoDePepper(t *testing.T) {
	SetPepper("pepper-antigo")
	h, _ := HashPassword("senha")
	if !strings.Contains(h, ",kid=1$") {
		t.Fatalf("hash deveria levar o id do pepper: %q", h)
	}
	if err := SetPeppers("2:pepper-novo,1:pepper-antigo"); err != nil {
		t.Fatal(err)
	}
	defer SetPepper("")
	if !CheckPassword("senha", h) {
		t.Fatal("hash do pepper antigo deveria continuar válido")
	}
	if !NeedsRehash(h) {
		t.Fatal("hash do pepper antigo deveria pedir rehash")
	}
	h2, _ := HashPassword("senha")
	if NeedsRehash(h2) || !CheckPassword("senha", h2) || !strings.Contains(h2, ",kid=2$") {
		t.Fatalf("hash novo: %q", h2)
	}
	// Pepper retirado da configuração: o hash dele não verifica mais.
	SetPeppers("2:pepper-novo")
	if CheckPassword("senha", h) {
		t.Fatal("hash de pepper removido não pode verificar")
	}
}

func TestDeriveKeySeparaFinalidades(t *testing.T) {
	if DeriveKey("s", "auth-token") == DeriveKey("s", "csrf") || DeriveKey("s", "x") == "s" {
		t.Fatal("chaves derivadas devem diferir por finalidade e do segredo original")
	}
}

func TestIsHash(t *testing.T) {
	SetPepper("p")
	defer SetPepper("")
	h, _ := HashPassword("x")
	if !IsHash(h) || IsHash("$argon2id$qualquer") || IsHash("texto") {
		t.Fatal("IsHash deveria aceitar só hash bem formado")
	}
}
