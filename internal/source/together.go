package source

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

// A national extension has only what its publisher added or changed. Together with the releases that it
// builds on, it is an edition. All rows have an id and a date, and of each id the newest row counts.

// together is the files of one or more releases, which are read as one.
type together struct {
	set   *archive.Set
	parts []part
	from  map[string]int8 // which part a file is from
	wins  map[[16]byte]newest
}

type part struct {
	files   []archive.File
	size    int64
	modules []archive.File
}

// newest says which part has the newest row with an id. Only ids that the largest part doesn't have alone
// are kept, because they are far fewer.
type newest struct {
	date uint32
	part int8
}

// combine puts releases together. With only one, nothing is different from reading it alone.
func combine(s *archive.Set, with []*archive.Set) (*together, error) {
	t := &together{set: s, from: map[string]int8{}}
	if len(with) > 9 {
		return nil, errors.New("these are too many releases")
	}
	for i, one := range append([]*archive.Set{s}, with...) {
		p := part{}
		for _, f := range one.Files {
			if len(with) > 0 {
				f.Name = fmt.Sprintf("%d/%s", i, f.Name) // two releases can have files with the same name
				t.from[f.Name] = int8(i)
			}
			p.files = append(p.files, f)
			p.size += f.Size
		}
		t.parts = append(t.parts, p)
	}
	return t, nil
}

// pick finds files by the start of their name and a part of it.
func (t *together) pick(start, kind string) (all []archive.File, each [][]archive.File) {
	for _, p := range t.parts {
		found := find(&archive.Set{Files: p.files}, func(b string) bool {
			// Test releases start with x.
			b = strings.TrimPrefix(b, "x")
			return strings.HasPrefix(b, start) && strings.Contains(b, kind) && strings.HasSuffix(b, ".txt")
		})
		all, each = append(all, found...), append(each, found)
	}
	return
}

func rowID(s string) (id [16]byte) {
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		binary.BigEndian.PutUint64(id[:], n)
		return
	}
	if b, err := hex.DecodeString(strings.ReplaceAll(s, "-", "")); err == nil && len(b) == 16 && len(s) == 36 {
		copy(id[:], b)
		return
	}
	b := sha256.Sum256([]byte(s))
	copy(id[:], b[:])
	return
}

func rowDate(r row) (uint32, error) {
	s := r.get("effectiveTime")
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || len(s) != 8 {
		return 0, errors.New("the date is not valid")
	}
	return uint32(n), nil
}

// compare finds out which rows are the newest. On the same day, the release that builds on the other counts.
func (t *together) compare(files []archive.File) error {
	if len(t.parts) == 1 {
		return nil
	}
	base := int8(0)
	for i, p := range t.parts {
		if p.size > t.parts[base].size {
			base = int8(i)
		}
	}
	t.wins = map[[16]byte]newest{}
	read := func(which func(part int8) bool, add bool) error {
		for _, f := range files {
			if !which(t.from[f.Name]) {
				continue
			}
			err := lines(t.set, f, tab, []string{"id", "effectiveTime"}, func(r row) error {
				id := rowID(r.get("id"))
				old, there := t.wins[id]
				if !there && !add {
					return nil
				}
				date, err := rowDate(r)
				if err != nil {
					return err
				}
				if p := t.from[f.Name]; !there || date > old.date || date == old.date && p < old.part {
					t.wins[id] = newest{date, p}
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := read(func(p int8) bool { return p != base }, true); err != nil {
		return err
	}
	return read(func(p int8) bool { return p == base }, false)
}

// lines reads a file without the rows that another release has a newer one for.
func (t *together) lines(f archive.File, need []string, fn func(row) error) error {
	if t.wins == nil {
		return lines(t.set, f, tab, need, fn)
	}
	from := t.from[f.Name]
	return lines(t.set, f, tab, append([]string{"id"}, need...), func(r row) error {
		if best, there := t.wins[rowID(r.get("id"))]; there && best.part != from {
			return nil
		}
		return fn(r)
	})
}

func (t *together) each(files []archive.File, need []string, fn func(row) error) error {
	for _, f := range files {
		if err := t.lines(f, need, fn); err != nil {
			return err
		}
	}
	return nil
}

// modelModule depends on nothing, so no file says which date it has. It comes with the core.
const modelModule = "900000000000012004"

// version works out which edition this is, and that all releases fit together: each says by itself which
// date of which others it was made for.
func (t *together) version(named string) (string, error) {
	type release struct {
		module, date string
		has          map[string]bool
		needs        map[string]string // module to date
	}
	var list []release
	own := ""
	for i, p := range t.parts {
		v := named
		if i > 0 || v == "" {
			var err error
			if v, err = edition(t.set, p.modules); err != nil {
				if i > 0 {
					err = errors.New("the files of a release that this one builds on don't say which one it is")
				}
				return "", err
			}
		}
		if len(t.parts) == 1 {
			return v, nil
		}
		if i == 0 {
			own = v
		}
		r := release{has: map[string]bool{}, needs: map[string]string{}}
		name, date, _ := strings.Cut(v, "/version/")
		r.module, r.date = path.Base(name), date
		type on struct{ module, date string }
		needs := map[on][]on{}
		for _, f := range p.modules {
			err := lines(t.set, f, tab, []string{"active", "moduleId", "referencedComponentId", "sourceEffectiveTime", "targetEffectiveTime"}, func(x row) error {
				if x.get("active") == "1" {
					a := on{strings.Clone(x.get("moduleId")), strings.Clone(x.get("sourceEffectiveTime"))}
					r.has[a.module] = true
					needs[a] = append(needs[a], on{strings.Clone(x.get("referencedComponentId")), strings.Clone(x.get("targetEffectiveTime"))})
				}
				return nil
			})
			if err != nil {
				return "", err
			}
		}
		seen := map[on]bool{}
		for next := []on{{r.module, r.date}}; len(next) > 0; {
			a := next[0]
			next = next[1:]
			if seen[a] {
				continue
			}
			seen[a] = true
			for _, b := range needs[a] {
				if old := r.needs[b.module]; old != "" && old != b.date {
					return "", fmt.Errorf("the files say that it builds on two versions of the module %s", b.module)
				}
				r.needs[b.module] = b.date
				next = append(next, b)
			}
		}
		list = append(list, r)
	}
	for i, r := range list {
		used := i == 0
		for j, other := range list {
			if i == j {
				continue
			}
			if r.module == other.module {
				return "", errors.New("the same release is there twice")
			}
			date, needed := other.needs[r.module]
			if needed && date != r.date {
				return "", fmt.Errorf("the releases don't fit together: one builds on %s/%s/version/%s, and this is the version %s", snomedURL, r.module, date, r.date)
			}
			used = used || needed
		}
		if !used {
			return "", fmt.Errorf("the release does not build on %s/%s", snomedURL, r.module)
		}
		for module, date := range r.needs {
			if module != modelModule && !slices.ContainsFunc(list, func(x release) bool { return x.has[module] }) {
				return "", fmt.Errorf("it also builds on %s/%s/version/%s, which is missing", snomedURL, module, date)
			}
		}
	}
	return own, nil
}
