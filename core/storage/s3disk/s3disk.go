// Package s3disk é o disco de storage para S3 e serviços compatíveis
// (MinIO, R2, Spaces…), sobre o adapter core/adapters/s3. Fica num pacote
// separado para o SDK da AWS só entrar no binário de quem usa.
//
//	ad := s3adapter.New("arquivos", "us-east-1", "http://localhost:9000", key, secret)
//	if err := ad.Configure(ctx); err != nil { ... }
//	fw.Storage.Register("s3", s3disk.New(ad.Value().Bucket("arquivos"), "https://cdn.site.com"))
package s3disk

import (
	"context"
	"io"
	"mime"
	"path"
	"strings"

	s3adapter "kyrux/core/adapters/s3"
	"kyrux/core/storage"
)

// Disk implementa storage.Disk num bucket.
type Disk struct {
	bucket  *s3adapter.Bucket
	baseURL string
}

// New cria o disco. baseURL é o endereço público dos objetos (CDN ou
// endpoint do bucket); vazio = URL() devolve "".
func New(bucket *s3adapter.Bucket, baseURL string) *Disk {
	return &Disk{bucket: bucket, baseURL: strings.TrimRight(baseURL, "/")}
}

func (d *Disk) Put(ctx context.Context, p string, r io.Reader) error {
	p, err := storage.Clean(p)
	if err != nil {
		return err
	}
	ct := mime.TypeByExtension(path.Ext(p))
	if ct == "" {
		ct = "application/octet-stream"
	}
	return d.bucket.Put(ctx, p, r, ct)
}

func (d *Disk) Get(ctx context.Context, p string) (io.ReadCloser, error) {
	p, err := storage.Clean(p)
	if err != nil {
		return nil, err
	}
	ok, err := d.bucket.Exists(ctx, p)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, storage.ErrNotFound
	}
	return d.bucket.Get(ctx, p)
}

func (d *Disk) Exists(ctx context.Context, p string) (bool, error) {
	p, err := storage.Clean(p)
	if err != nil {
		return false, err
	}
	return d.bucket.Exists(ctx, p)
}

func (d *Disk) Delete(ctx context.Context, p string) error {
	p, err := storage.Clean(p)
	if err != nil {
		return err
	}
	return d.bucket.Delete(ctx, p)
}

func (d *Disk) List(ctx context.Context, prefix string) ([]string, error) {
	return d.bucket.List(ctx, prefix)
}

func (d *Disk) URL(p string) string {
	if d.baseURL == "" {
		return ""
	}
	c, err := storage.Clean(p)
	if err != nil {
		return ""
	}
	return d.baseURL + "/" + c
}

var _ storage.Disk = (*Disk)(nil)
