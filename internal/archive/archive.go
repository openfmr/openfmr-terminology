// Package archive reads the files that publishers give out: a zip, a FHIR package (.tgz), a folder or
// one file. It never unpacks to the disk, and stops when an archive is larger than it may be.
package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// The largest known release, SNOMED CT with a national extension, unpacks to a few GB.
var (
	MaxFiles       = 200_000
	MaxBytes int64 = 30 << 30
)

// ErrTooLarge says that an archive unpacks to more than is allowed.
var ErrTooLarge = errors.New("it unpacks to more than is allowed")

// File is one file of a set.
type File struct {
	Name string // with /, from the root of the archive or folder
	Size int64  // unpacked, as the archive says
	open func() (io.ReadCloser, error)
}

// Set is the files of one release.
type Set struct {
	Files []File
	// Read is called with the number of unpacked bytes, each time some were read.
	Read func(n int)

	tgz   string
	close func() error
}

// Open opens a zip, a .tgz, a folder or a single file.
func Open(name string) (*Set, error) {
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	s := &Set{close: func() error { return nil }}
	lower := strings.ToLower(name)
	switch {
	case info.IsDir():
		err = s.folder(name)
	case strings.HasSuffix(lower, ".zip"):
		err = s.zip(name)
	case strings.HasSuffix(lower, ".tgz"), strings.HasSuffix(lower, ".tar.gz"):
		s.tgz = name
	default:
		s.Files = []File{{filepath.Base(name), info.Size(), func() (io.ReadCloser, error) { return os.Open(name) }}}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the archive.
func (s *Set) Close() error { return s.close() }

func (s *Set) add(f File, total *int64) error {
	*total += f.Size
	if len(s.Files) >= MaxFiles || f.Size < 0 || *total > MaxBytes || *total < 0 {
		return ErrTooLarge
	}
	s.Files = append(s.Files, f)
	return nil
}

func (s *Set) folder(root string) error {
	var total int64
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() { // links are not followed
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return s.add(File{filepath.ToSlash(rel), info.Size(), func() (io.ReadCloser, error) { return os.Open(p) }}, &total)
	})
}

func (s *Set) zip(name string) error {
	z, err := zip.OpenReader(name)
	if err != nil {
		return fmt.Errorf("the zip file is damaged: %w", err)
	}
	s.close = z.Close
	var total int64
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if err := s.add(File{f.Name, int64(f.UncompressedSize64), f.Open}, &total); err != nil {
			return err
		}
	}
	return nil
}

// Open opens a file. It gives an error if the file is longer than the archive says.
func (s *Set) Open(f File) (io.ReadCloser, error) {
	r, err := f.open()
	if err != nil {
		return nil, err
	}
	return &counted{r, r, f.Size, s}, nil
}

// Each calls fn for every file, in the order of the archive. Only this works for a .tgz.
func (s *Set) Each(fn func(name string, size int64, r io.Reader) error) error {
	if s.tgz == "" {
		for _, f := range s.Files {
			r, err := s.Open(f)
			if err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
			err = fn(f.Name, f.Size, r)
			r.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	file, err := os.Open(s.tgz)
	if err != nil {
		return err
	}
	defer file.Close()
	zipped, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("the .tgz file is damaged: %w", err)
	}
	left := &limited{zipped, MaxBytes}
	t := tar.NewReader(left)
	for n := 0; ; n++ {
		h, err := t.Next()
		if err == io.EOF {
			// Read to the end, so that a damaged end is noticed.
			_, err = io.Copy(io.Discard, left)
			if err != nil {
				return fmt.Errorf("the .tgz file is damaged: %w", err)
			}
			return nil
		}
		if errors.Is(err, ErrTooLarge) || n >= MaxFiles {
			return ErrTooLarge
		}
		if err != nil {
			return fmt.Errorf("the .tgz file is damaged: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := fn(path.Clean(h.Name), h.Size, &counted{t, nil, h.Size, s}); err != nil {
			return err
		}
	}
}

type counted struct {
	r     io.Reader
	c     io.Closer
	left  int64
	owner *Set
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, ErrTooLarge
	}
	if n > 0 && c.owner.Read != nil {
		c.owner.Read(n)
	}
	return n, err
}

func (c *counted) Close() error {
	if c.c == nil {
		return nil
	}
	return c.c.Close()
}

type limited struct {
	r    io.Reader
	left int64
}

func (l *limited) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if l.left -= int64(n); l.left < 0 {
		return 0, ErrTooLarge
	}
	return n, err
}

// Peek opens a file to look at its start. That does not count as progress.
func (f File) Peek() (io.ReadCloser, error) { return f.open() }
