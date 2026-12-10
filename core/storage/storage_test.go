package storage

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalDisk(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, err := NewLocal(filepath.Join(dir, "medias"), "/medias/")
	if err != nil {
		t.Fatal(err)
	}
	if err := PutBytes(ctx, d, "docs/a/contrato.pdf", []byte("PDF")); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadAll(ctx, d, "docs/a/contrato.pdf"); err != nil || string(b) != "PDF" {
		t.Fatalf("read = %q %v", b, err)
	}
	if ok, _ := d.Exists(ctx, "docs/a/contrato.pdf"); !ok {
		t.Fatal("exists")
	}
	if got := d.URL("docs/a/contrato.pdf"); got != "/medias/docs/a/contrato.pdf" {
		t.Fatalf("url = %q", got)
	}
	list, _ := d.List(ctx, "docs/")
	if len(list) != 1 || list[0] != "docs/a/contrato.pdf" {
		t.Fatalf("list = %v", list)
	}
	if err := d.Delete(ctx, "docs/a/contrato.pdf"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Get(ctx, "docs/a/contrato.pdf"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get após delete: %v", err)
	}
	if err := d.Delete(ctx, "nao/existe.txt"); err != nil {
		t.Fatalf("delete de inexistente deve ser ok: %v", err)
	}
}

func TestLocalDiskRecusaEscapar(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, _ := NewLocal(filepath.Join(dir, "medias"), "")
	for _, p := range []string{"../fora.txt", "/etc/passwd", "a/../../fora.txt", "..\\fora.txt", ""} {
		if err := PutBytes(ctx, d, p, []byte("x")); err == nil {
			t.Errorf("Put(%q) deveria falhar", p)
		}
	}
	// link simbólico apontando para fora da raiz: os.Root não segue
	os.WriteFile(filepath.Join(dir, "segredo.txt"), []byte("s"), 0o600)
	os.Symlink(filepath.Join(dir, "segredo.txt"), filepath.Join(dir, "medias", "link.txt"))
	if _, err := d.Get(ctx, "link.txt"); err == nil {
		t.Error("Get por symlink para fora da raiz deveria falhar")
	}
	if _, err := os.Stat(filepath.Join(dir, "fora.txt")); err == nil {
		t.Error("arquivo escapou da raiz")
	}
}

func TestPutUploadEManager(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	fw, _ := w.CreateFormFile("foto", "../../Minha Foto.JPG")
	fw.Write([]byte("JPEG"))
	w.Close()
	req := httptest.NewRequest("POST", "/", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.ParseMultipartForm(1 << 20)
	fh := req.MultipartForm.File["foto"][0]

	m := NewManager("local")
	d, _ := NewLocal(t.TempDir(), "/m")
	m.Register("local", d)
	p, err := PutUpload(context.Background(), m.Disk(), "fotos", fh)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p, "fotos/") || !strings.HasSuffix(p, ".jpg") || strings.Contains(p, "Minha") {
		t.Fatalf("caminho = %q", p)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("disco inexistente deveria dar panic")
		}
	}()
	m.Disk("s3")
}

func TestLocalPastaCriadaSoAoGravar(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ainda", "nao")
	d, err := NewLocal(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ok, err := d.Exists(ctx, "a.txt"); ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := d.Get(ctx, "a.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if l, err := d.List(ctx, ""); len(l) != 0 || err != nil {
		t.Fatal(l, err)
	}
	if err := d.Delete(ctx, "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("leitura criou a pasta")
	}
	if err := PutBytes(ctx, d, "a.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
}
