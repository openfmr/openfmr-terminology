// Package source reads code systems from the files of their publishers. It refuses files that are
// damaged or incomplete, and says which file and line, but never repeats what the line says.
package source

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

// System is one version of a code system.
type System struct {
	URL, Version, Title, Language string
	// Content is as in FHIR. Only "complete" allows the answer that a code does not exist.
	Content string
	// Unsure has the starts of codes that may exist although they were not in the files. A code that
	// starts so and is not found is unknown, not wrong.
	Unsure []string
	// Hierarchy is what its hierarchy means, as in FHIR. Only with "is-a" can the server say whether a
	// code is under another. It is empty if the files don't say what is under what.
	Hierarchy string
	// Properties are those that the files define, also if no code has them.
	Properties []string
	// Meanings says which properties mean status, inactive or deprecated as FHIR defines these. It is nil
	// if the files are not in the format of FHIR.
	Meanings map[string]string
	// Notice is what the files themselves say about the rights to them.
	Notice string
	// Supplements is the code system that this one only adds to, if Content is "supplement", and
	// SupplementsVersion its version, or "" for all. Global says to use it also if nobody asks for it.
	Supplements, SupplementsVersion string
	Global                          bool
	// CaseSensitive is nil if the publisher does not say.
	CaseSensitive *bool
}

// Concept is one code.
type Concept struct {
	Code, Display string
	Inactive      bool
	// Abstract codes group others and are not for records.
	Abstract bool
	// Place marks a place in the hierarchy that has no code of its own, such as a chapter of ICD-11.
	// Code is then the publisher's name for it.
	Place bool
}

// Name is another text of a code.
type Name struct {
	Language, Kind, Text string
	// Preferred and Acceptable have the SNOMED CT language reference sets that say so.
	Preferred, Acceptable []string
}

// Property is a fact about a code. Kind is a FHIR type, such as string or code.
type Property struct{ Code, Kind, Value string }

// Relation links two codes of SNOMED CT, other than by is-a. Value is set instead of Target for
// numbers and texts.
type Relation struct {
	Source, Type, Target, Value string
	Group                       int
}

// Resource is a ValueSet or a ConceptMap.
type Resource struct {
	Type, URL, Version string
	JSON               []byte
}

// Out takes what was read. A code must be given with Concept before it is used.
type Out interface {
	// Stage starts a part of the work of which the size is known, in bytes.
	Stage(name string, size int64) error
	// System starts a version of a code system. All codes after it belong to it. It returns false if
	// the same version is loaded already and this one is to be left out.
	System(System) (bool, error)
	Concept(Concept) error
	Has(code string) bool
	Name(code string, n Name) error
	Property(code string, p Property) error
	Parent(child, parent string) error
	Relation(Relation) error
	Member(refset, code string) error
	// Rules says what may be in codes that are made of several codes.
	Rules(Rules)
	Resource(Resource) error
	// Map starts a map and returns its number, for Mapping.
	Map(Map) (int, error)
	Mapping(Mapping) error
	// LeavesOut says whether what is not supported can be left out, with a note.
	LeavesOut() bool
	// Note adds a line to the report of the load.
	Note(format string, args ...any)
}

// Rules are those of SNOMED CT's machine readable concept model (MRCM) that every expression must follow.
// An attribute without rules is one of which nobody can say where it may be.
type Rules struct {
	Uses   []Use
	Ranges []Range
	// Domains has the ECL expressions that say what is in a domain.
	Domains map[string]string
}

// Use says that an attribute may be used for the concepts of a domain.
type Use struct {
	Attribute, Domain string
	Grouped           bool
	Most, InGroup     int // how often, in all and in one group, or -1
}

// Range is an ECL expression for the values of an attribute, or one for numbers such as dec(>#0..).
type Range struct {
	Attribute, Values string
	// Expressions says that it is only for codes that are made of several codes. It comes first.
	Expressions bool
}

// Options say what the files can't.
type Options struct {
	URL, Version, Title, Language string
	CSV                           CSV
	// Complete says that a table, or a small SNOMED CT release, has all codes, also retired ones. The
	// files can't say that themselves.
	Complete bool
	// MapSystems says which code system a simple map of SNOMED CT is for, by its reference set.
	MapSystems map[string]string
	// With has the releases that a SNOMED CT extension builds on, such as the international edition.
	With []*archive.Set
}

// Formats has a reader for each format.
var Formats = map[string]func(*archive.Set, Options, Out) error{
	"snomed": SNOMED,
	"loinc":  LOINC,
	"icd11":  ICD11,
	"icd10":  ICD10,
	"csv":    Table,
	"fhir":   FHIR,
}

const (
	maxCode = 200
	maxText = 20_000
	maxLine = 4 << 20
)

// CheckCode reports why a code can't be saved.
func CheckCode(c string) error {
	if c == "" {
		return errors.New("a code is empty")
	}
	if len(c) > maxCode || strings.TrimSpace(c) != c || !CheckText(c) {
		return errors.New("it has a code that is too long or has characters that a code can't have")
	}
	return nil
}

// CheckText reports whether a text can be saved.
func CheckText(s string) bool {
	return len(s) <= maxText && utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

// style is how a table is written.
type style int

const (
	comma     style = iota // CSV
	tab                    // tabs, and quotes mean nothing, as in SNOMED CT
	quotedTab              // tabs, with quotes as in CSV, as in ICD-11
)

// row gives the values of one line by the name of the column.
type row struct {
	at   map[string]int
	cols []string
}

func (r row) get(name string) string {
	if i, ok := r.at[name]; ok {
		return r.cols[i]
	}
	return ""
}

func (r row) has(name string) bool { _, ok := r.at[name]; return ok }
func (r row) width() int           { return len(r.cols) }

// lines calls fn for each line after the first, which must have the names in need.
func lines(s *archive.Set, f archive.File, how style, need []string, fn func(row) error) error {
	wrap := func(err error) error { return fmt.Errorf("%s: %w", path.Base(f.Name), err) }
	file, err := s.Open(f)
	if err != nil {
		return wrap(err)
	}
	defer file.Close()
	next := split(newReader(file), how)
	head, _, err := next()
	if err != nil {
		if err == io.EOF {
			err = errors.New("it is empty")
		}
		return wrap(err)
	}
	one := row{at: map[string]int{}}
	for i, name := range head {
		one.at[strings.TrimSpace(strings.Clone(name))] = i
	}
	width := len(head)
	for _, name := range need {
		if _, ok := one.at[name]; !ok {
			names := slices.Clone(head[:min(width, 40)])
			return wrap(fmt.Errorf("it has no column %q, only %.60q", name, names))
		}
	}
	for {
		cols, line, err := next()
		if err == io.EOF {
			return nil
		}
		if err == nil && how == quotedTab && len(cols) == width-1 {
			cols = append(cols, "") // the last column of ICD-11 is only a heading with the version
		}
		if err == nil && len(cols) != width {
			err = fmt.Errorf("it has %d columns, and the first line has %d", len(cols), width)
		}
		if err == nil {
			one.cols = cols
			err = fn(one)
		}
		if err != nil {
			return wrap(fmt.Errorf("line %d: %w", line, err))
		}
	}
}

func split(r *bufio.Reader, how style) func() ([]string, int, error) {
	if how == tab {
		s := bufio.NewScanner(r)
		s.Buffer(make([]byte, 1<<16), maxLine)
		line := 0
		var cols []string
		return func() ([]string, int, error) {
			line++
			if !s.Scan() {
				if s.Err() != nil {
					return nil, line, s.Err()
				}
				return nil, line, io.EOF
			}
			cols = cols[:0]
			for t := range strings.SplitSeq(s.Text(), "\t") {
				cols = append(cols, t)
			}
			return cols, line, nil
		}
	}
	c := csv.NewReader(r)
	c.FieldsPerRecord, c.ReuseRecord = -1, true
	if how == quotedTab {
		c.Comma = '\t'
	}
	return func() ([]string, int, error) {
		cols, err := c.Read()
		if err != nil {
			var p *csv.ParseError
			if errors.As(err, &p) {
				return nil, p.Line, p.Err
			}
			return nil, 0, err
		}
		line, _ := c.FieldPos(0)
		return cols, line, nil
	}
}

// find returns the files with this in their name, without the folder.
func find(s *archive.Set, match func(base string) bool) []archive.File {
	var found []archive.File
	for _, f := range s.Files {
		if match(strings.ToLower(path.Base(f.Name))) && !strings.Contains(f.Name, "__MACOSX/") {
			found = append(found, f)
		}
	}
	return found
}

func sizes(files ...[]archive.File) (n int64) {
	for _, list := range files {
		for _, f := range list {
			n += f.Size
		}
	}
	return n
}

func newReader(r io.Reader) *bufio.Reader {
	b := bufio.NewReaderSize(r, 1<<17)
	if start, _ := b.Peek(3); bytes.Equal(start, []byte("\uFEFF")) {
		_, _ = b.Discard(3)
	}
	return b
}
