// Package storage dá uma API única para gravar e ler arquivos, qualquer que
// seja o destino: pasta local, S3, MinIO ou outro serviço compatível.
//
//	disk := fw.Storage.Disk()              // disco padrão (STORAGE_DISK)
//	err  := disk.Put(ctx, "contratos/42.pdf", arquivo)
//	url  := disk.URL("contratos/42.pdf")   // /medias/contratos/42.pdf
//
//	// upload de formulário, com nome aleatório e a extensão original:
//	fh, _ := ctx.File("foto")
//	path, err := storage.PutUpload(ctx.Request.Context(), fw.Storage.Disk(), "fotos", fh)
//
// O disco "local" vem configurado (STORAGE_LOCAL_ROOT, padrão "medias",
// servido em /medias/). Para S3/MinIO, registre um disco com o subpacote
// s3disk (que importa o SDK da AWS só se você usar):
//
//	fw.Storage.Register("s3", s3disk.New(bucket, "https://cdn.site.com"))
package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// ErrNotFound é devolvido por Get quando o arquivo não existe.
var ErrNotFound = errors.New("storage: arquivo não encontrado")

// Disk é um destino de arquivos. Os caminhos usam "/" e são relativos à
// raiz do disco; ".." e caminhos absolutos são recusados.
type Disk interface {
	Put(ctx context.Context, path string, r io.Reader) error
	Get(ctx context.Context, path string) (io.ReadCloser, error)
	Exists(ctx context.Context, path string) (bool, error)
	Delete(ctx context.Context, path string) error
	List(ctx context.Context, prefix string) ([]string, error)
	URL(path string) string
}

// Manager guarda os discos por nome.
type Manager struct {
	mu    sync.RWMutex
	disks map[string]Disk
	def   string
}

// NewManager cria um Manager com o disco padrão def.
func NewManager(def string) *Manager { return &Manager{disks: map[string]Disk{}, def: def} }

// Register adiciona (ou troca) o disco name.
func (m *Manager) Register(name string, d Disk) {
	m.mu.Lock()
	m.disks[name] = d
	m.mu.Unlock()
}

// SetDefault troca o disco padrão.
func (m *Manager) SetDefault(name string) {
	m.mu.Lock()
	m.def = name
	m.mu.Unlock()
}

// Disk devolve o disco name (ou o padrão). Panic se não existir — nome de
// disco errado é erro de programação.
func (m *Manager) Disk(name ...string) Disk {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := m.def
	if len(name) > 0 && name[0] != "" {
		n = name[0]
	}
	d, ok := m.disks[n]
	if !ok {
		panic(fmt.Sprintf("storage: disco %q não registrado", n))
	}
	return d
}

// Names lista os discos registrados.
func (m *Manager) Names() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.disks))
	for n := range m.disks {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Clean normaliza um caminho de arquivo e recusa os que saem da raiz.
func Clean(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("storage: caminho absoluto não permitido: %q", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("storage: caminho com '..' não permitido: %q", p)
		}
	}
	c := path.Clean(p)
	if c == "." || c == "" {
		return "", fmt.Errorf("storage: caminho vazio")
	}
	return c, nil
}

// PutBytes grava b em path.
func PutBytes(ctx context.Context, d Disk, path string, b []byte) error {
	return d.Put(ctx, path, bytes.NewReader(b))
}

// ReadAll lê o arquivo inteiro.
func ReadAll(ctx context.Context, d Disk, path string) ([]byte, error) {
	rc, err := d.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// PutUpload grava um upload de formulário em dir com nome aleatório (a
// extensão original é mantida, em minúsculas) e devolve o caminho gravado.
// O nome enviado pelo cliente nunca é usado no caminho.
func PutUpload(ctx context.Context, d Disk, dir string, fh *multipart.FileHeader) (string, error) {
	src, err := fh.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()
	ext := strings.ToLower(filepath.Ext(fh.Filename))
	if len(ext) > 10 || strings.ContainsAny(ext, "/\\ ") {
		ext = ""
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	p := strings.Trim(dir, "/") + "/" + hex.EncodeToString(rnd[:]) + ext
	p = strings.TrimPrefix(p, "/")
	if err := d.Put(ctx, p, src); err != nil {
		return "", err
	}
	return p, nil
}
