package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func zipped(t *testing.T) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("a/b.txt")
	_, _ = w.Write(bytes.Repeat([]byte("made up "), 1000))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tarred(t *testing.T) []byte {
	var b bytes.Buffer
	g := gzip.NewWriter(&b)
	w := tar.NewWriter(g)
	body := bytes.Repeat([]byte("made up "), 1000)
	_ = w.WriteHeader(&tar.Header{Name: "a/b.txt", Mode: 0o600, Size: int64(len(body))})
	_, _ = w.Write(body)
	_ = w.Close()
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func all(name string) (int, error) {
	s, err := Open(name)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	total, counted := 0, 0
	s.Read = func(n int) { counted += n }
	err = s.Each(func(_ string, _ int64, r io.Reader) error {
		b, err := io.ReadAll(r)
		total += len(b)
		return err
	})
	if err == nil && counted != total {
		return 0, errors.New("the progress is wrong")
	}
	return total, err
}

func TestReadsEveryKind(t *testing.T) {
	folder := t.TempDir()
	_ = os.MkdirAll(filepath.Join(folder, "a"), 0o700)
	_ = os.WriteFile(filepath.Join(folder, "a", "b.txt"), make([]byte, 8000), 0o600)
	for _, name := range []string{folder, write(t, "x.zip", zipped(t)), write(t, "x.tgz", tarred(t)), write(t, "x.txt", make([]byte, 8000))} {
		if n, err := all(name); err != nil || n != 8000 {
			t.Errorf("%s: %d bytes, %v", name, n, err)
		}
	}
}

func TestDamagedAndTooLarge(t *testing.T) {
	z, g := zipped(t), tarred(t)
	flipped := bytes.Clone(z)
	flipped[45] ^= 0xff
	for what, name := range map[string]string{
		"a zip that was cut off": write(t, "a.zip", z[:len(z)/2]),
		"a changed zip":          write(t, "b.zip", flipped),
		"a tgz that was cut off": write(t, "c.tgz", g[:len(g)-6]),
		"a tgz that is not one":  write(t, "d.tgz", []byte("made up")),
	} {
		if _, err := all(name); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	old := MaxBytes
	defer func() { MaxBytes = old }()
	MaxBytes = 5000
	for _, name := range []string{write(t, "x.zip", z), write(t, "x.tgz", g)} {
		if _, err := all(name); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
