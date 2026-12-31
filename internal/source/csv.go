package source

import (
	"bufio"
	"errors"
	"slices"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

// CSV names the columns of a table.
type CSV struct {
	Code, Display, Parent string
	Only                  map[string]string // only lines with these values in these columns
	// Complete says that the table has all codes, also retired ones. Files can't say that themselves.
	Complete bool
	// Parents is a second table that says what is wider than what, or nil.
	Parents                *archive.Set
	ParentsCode, ParentsUp string
	ParentsOnly            map[string]string
}

// Table reads a table in which one column has the codes. If its first line has a tab, tabs separate the
// columns and quotes mean nothing.
func Table(s *archive.Set, o Options, out Out) error {
	if len(s.Files) != 1 || o.CSV.Parents != nil && len(o.CSV.Parents.Files) != 1 {
		return errors.New("give one file, not an archive or a folder")
	}
	if o.URL == "" || o.Version == "" || o.CSV.Code == "" {
		return errors.New("-url, -version and -code are needed")
	}
	f, content := s.Files[0], "fragment"
	if o.CSV.Complete {
		content = "complete"
	} else {
		out.Note("without -complete, a code that is not in the file is answered with \"not known\", not with \"wrong\"")
	}
	hierarchy := ""
	if o.CSV.Parent != "" || o.CSV.Parents != nil {
		hierarchy = "is-a"
	}
	if _, err := out.System(System{URL: o.URL, Version: o.Version, Title: o.Title, Language: o.Language, Content: content, Hierarchy: hierarchy}); err != nil {
		return err
	}
	size := f.Size
	if o.CSV.Parent != "" {
		size *= 2
	}
	if err := out.Stage("reading the codes", size); err != nil {
		return err
	}
	how, err := styleOf(f)
	if err != nil {
		return err
	}
	wanted := func(r row, only map[string]string) bool {
		for name, value := range only {
			if r.get(name) != value {
				return false
			}
		}
		return true
	}
	need := func(only map[string]string, names ...string) []string {
		for name := range only {
			names = append(names, name)
		}
		return slices.DeleteFunc(names, func(n string) bool { return n == "" })
	}
	columns := need(o.CSV.Only, o.CSV.Code, o.CSV.Display, o.CSV.Parent)
	n := 0
	err = lines(s, f, how, columns, func(r row) error {
		if !wanted(r, o.CSV.Only) {
			return nil
		}
		n++
		code := strings.Clone(r.get(o.CSV.Code))
		if out.Has(code) {
			return errors.New("the code is there twice")
		}
		return out.Concept(Concept{Code: code, Display: strings.Clone(r.get(o.CSV.Display))})
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("no codes were found; look at the names of the columns and at -only")
	}
	up := func(s *archive.Set, how style, columns []string, only map[string]string, code, parent string) error {
		return lines(s, s.Files[0], how, columns, func(r row) error {
			if !wanted(r, only) || r.get(parent) == "" {
				return nil
			}
			return out.Parent(strings.Clone(r.get(code)), strings.Clone(r.get(parent)))
		})
	}
	if o.CSV.Parent != "" {
		if err := up(s, how, columns, o.CSV.Only, o.CSV.Code, o.CSV.Parent); err != nil {
			return err
		}
	}
	if p := o.CSV.Parents; p != nil {
		if o.CSV.ParentsCode == "" || o.CSV.ParentsUp == "" {
			return errors.New("the file with wider codes needs the names of two columns")
		}
		if err := out.Stage("reading the wider codes", p.Files[0].Size); err != nil {
			return err
		}
		p.Read = s.Read
		if how, err = styleOf(p.Files[0]); err != nil {
			return err
		}
		return up(p, how, need(o.CSV.ParentsOnly, o.CSV.ParentsCode, o.CSV.ParentsUp), o.CSV.ParentsOnly, o.CSV.ParentsCode, o.CSV.ParentsUp)
	}
	return nil
}

func styleOf(f archive.File) (style, error) {
	r, err := f.Peek()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	first, err := bufio.NewReaderSize(r, 1<<16).ReadSlice('\n')
	if err != nil && len(first) == 0 {
		return 0, errors.New("the file is empty")
	}
	if strings.Contains(string(first), "\t") {
		return tab, nil
	}
	return comma, nil
}
