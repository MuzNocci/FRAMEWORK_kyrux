package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// defaultRepo é o repositório de onde o framework é baixado. KRX_REPO troca
// (ex.: um fork); KRX_SOURCE (ou --from) usa um diretório ou .tar.gz local.
const defaultRepo = "MuzNocci/FRAMEWORK_kyrux"

const maxArchiveBytes = 256 << 20 // limite do que é extraído (o framework tem ~5 MB)

var httpClient = &http.Client{Timeout: 60 * time.Second}

func repo() string {
	if r := os.Getenv("KRX_REPO"); r != "" {
		return r
	}
	return defaultRepo
}

// source é uma cópia do framework pronta para ser copiada.
type source struct {
	Dir     string // raiz do framework extraído
	Ref     string // tag, branch ou "local"
	Commit  string // SHA, quando conhecido
	cleanup func()
}

func (s *source) Close() {
	if s.cleanup != nil {
		s.cleanup()
	}
}

// fetch obtém o framework: de from (diretório ou .tar.gz), de KRX_SOURCE ou
// do GitHub na versão pedida ("" = a tag semver mais nova, ou main).
func fetch(from, version string) (*source, error) {
	if from == "" {
		from = os.Getenv("KRX_SOURCE")
	}
	if from != "" {
		return fetchLocal(from)
	}

	ref := version
	if ref == "" {
		ref = latestTag()
	}
	commit := resolveCommit(ref)
	dl := ref
	if commit != "" {
		dl = commit
	}
	url := "https://codeload.github.com/" + repo() + "/tar.gz/" + dl
	fmt.Printf("baixando %s (%s)...\n", repo(), describeRef(ref, commit))

	resp, err := get(url, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("versão %q não encontrada em %s", ref, repo())
		}
		return nil, fmt.Errorf("download falhou: HTTP %d", resp.StatusCode)
	}
	s, err := extractToTemp(resp.Body)
	if err != nil {
		return nil, err
	}
	s.Ref, s.Commit = ref, commit
	return s, nil
}

func describeRef(ref, commit string) string {
	if commit != "" && len(commit) >= 7 {
		return ref + " @ " + commit[:7]
	}
	return ref
}

func fetchLocal(from string) (*source, error) {
	st, err := os.Stat(from)
	if err != nil {
		return nil, fmt.Errorf("fonte local: %w", err)
	}
	if st.IsDir() {
		abs, _ := filepath.Abs(from)
		return &source{Dir: abs, Ref: "local"}, nil
	}
	f, err := os.Open(from)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s, err := extractToTemp(f)
	if err != nil {
		return nil, err
	}
	s.Ref = "local"
	return s, nil
}

func get(url, accept string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "krx")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return httpClient.Do(req)
}

// latestTag devolve a maior tag semver do repositório, ou "main" se não houver
// (ou se a API do GitHub não responder).
func latestTag() string {
	resp, err := get("https://api.github.com/repos/"+repo()+"/tags?per_page=100", "application/vnd.github+json")
	if err != nil {
		return "main"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "main"
	}
	var tags []struct{ Name string }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&tags); err != nil {
		return "main"
	}
	var vs []string
	for _, t := range tags {
		if isSemver(t.Name) {
			vs = append(vs, t.Name)
		}
	}
	if len(vs) == 0 {
		return "main"
	}
	sort.Slice(vs, func(i, j int) bool { return compareSemver(vs[i], vs[j]) > 0 })
	return vs[0]
}

// resolveCommit troca ref pelo SHA do commit; "" se não conseguir.
func resolveCommit(ref string) string {
	resp, err := get("https://api.github.com/repos/"+repo()+"/commits/"+ref, "application/vnd.github.sha")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	sha := strings.TrimSpace(string(b))
	if len(sha) != 40 {
		return ""
	}
	return sha
}

// extractToTemp extrai um .tar.gz do GitHub (com uma pasta raiz) num
// diretório temporário. Só arquivos e pastas comuns; caminhos que saem da
// raiz são recusados.
func extractToTemp(r io.Reader) (*source, error) {
	tmp, err := os.MkdirTemp("", "krx-*")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	if err := extractTarGz(r, tmp); err != nil {
		cleanup()
		return nil, err
	}
	// o GitHub põe tudo dentro de <repo>-<ref>/
	root := tmp
	if ents, err := os.ReadDir(tmp); err == nil && len(ents) == 1 && ents[0].IsDir() {
		root = filepath.Join(tmp, ents[0].Name())
	}
	if _, err := os.Stat(filepath.Join(root, "core")); err != nil {
		cleanup()
		return nil, errors.New("o arquivo baixado não parece ser o Kyrux Framework (sem core/)")
	}
	return &source{Dir: root, cleanup: cleanup}, nil
}

func extractTarGz(r io.Reader, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("arquivo inválido: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("arquivo inválido: %w", err)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." || strings.HasPrefix(name, "../") || name == ".." || path.IsAbs(name) {
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > maxArchiveBytes {
				return errors.New("arquivo grande demais")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, io.LimitReader(tr, h.Size)); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		default:
			// links e especiais: ignorados
		}
	}
}

// copyTree copia src em dst. skip recebe o caminho relativo (com "/") e
// diz se a entrada fica de fora.
func copyTree(src, dst string, skip func(rel string, dir bool) bool) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if skip != nil && skip(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(p, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
