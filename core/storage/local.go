package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Local grava numa pasta do servidor. As operações passam por os.Root:
// nenhum caminho (nem link simbólico) consegue sair da pasta raiz.
type Local struct {
	root    string
	baseURL string
}

// NewLocal cria um disco na pasta root (criada se não existir), com URLs
// públicas em baseURL (ex: "/medias"; vazio = sem URL pública).
// A pasta é criada na primeira gravação, não aqui.
func NewLocal(root, baseURL string) (*Local, error) {
	if root == "" {
		return nil, errors.New("storage: pasta do disco local vazia")
	}
	return &Local{root: root, baseURL: strings.TrimRight(baseURL, "/")}, nil
}

// create abre a raiz, criando a pasta (gravação).
func (l *Local) create() (*os.Root, error) {
	if err := os.MkdirAll(l.root, 0o750); err != nil {
		return nil, err
	}
	return os.OpenRoot(l.root)
}

// open abre a raiz para leitura; pasta ainda inexistente dá fs.ErrNotExist,
// que cada operação trata como "arquivo não existe".
func (l *Local) open() (*os.Root, error) { return os.OpenRoot(l.root) }

func (l *Local) Put(ctx context.Context, p string, r io.Reader) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	root, err := l.create()
	if err != nil {
		return err
	}
	defer root.Close()
	if dir := path.Dir(p); dir != "." {
		if err := root.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	// grava num temporário e renomeia: quem lê nunca vê arquivo pela metade
	tmp := p + ".tmp-upload"
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, readerCtx{ctx, r}); err != nil {
		f.Close()
		root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		root.Remove(tmp)
		return err
	}
	return root.Rename(tmp, p)
}

func (l *Local) Get(ctx context.Context, p string) (io.ReadCloser, error) {
	p, err := Clean(p)
	if err != nil {
		return nil, err
	}
	root, err := l.open()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

func (l *Local) Exists(ctx context.Context, p string) (bool, error) {
	p, err := Clean(p)
	if err != nil {
		return false, err
	}
	root, err := l.open()
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer root.Close()
	_, err = root.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (l *Local) Delete(ctx context.Context, p string) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	root, err := l.open()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (l *Local) List(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	err := fs.WalkDir(os.DirFS(l.root), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasPrefix(p, prefix) && !strings.HasSuffix(p, ".tmp-upload") {
			out = append(out, p)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) && len(out) == 0 {
		return nil, nil // pasta ainda não criada: disco vazio
	}
	return out, err
}

func (l *Local) URL(p string) string {
	if l.baseURL == "" {
		return ""
	}
	c, err := Clean(p)
	if err != nil {
		return ""
	}
	return l.baseURL + "/" + c
}

// readerCtx interrompe a cópia se o context for cancelado.
type readerCtx struct {
	ctx context.Context
	r   io.Reader
}

func (rc readerCtx) Read(p []byte) (int, error) {
	if err := rc.ctx.Err(); err != nil {
		return 0, err
	}
	return rc.r.Read(p)
}
