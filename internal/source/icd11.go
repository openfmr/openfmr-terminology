package source

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

const icd11URL = "http://id.who.int/icd/release/11/mms"

var icd11Version = regexp.MustCompile(`^Version:(\d{4} [A-Z][a-z]{2})\b`)

// ICD11 reads the file SimpleTabulation of the linearization MMS.
func ICD11(s *archive.Set, o Options, out Out) error {
	files := find(s, func(b string) bool { return strings.HasPrefix(b, "simpletabulation") && strings.HasSuffix(b, ".txt") })
	if len(files) != 1 {
		return errors.New("one file SimpleTabulation-ICD-11-MMS-….txt is needed")
	}
	f := files[0]
	version, link := o.Version, "Linearization URI"
	head := errors.New("head")
	err := columns(s, f, func(names []string) error {
		for _, n := range names {
			if n == "Linearization (release) URI" {
				link = n
			}
			if m := icd11Version.FindStringSubmatch(n); m != nil && version == "" {
				if t, err := time.Parse("2006 Jan", m[1]); err == nil {
					version = t.Format("2006-01")
				}
			}
		}
		return head
	})
	if err != head {
		return err
	}
	if version == "" {
		return errors.New("the file does not say which version this is; name it with -version, such as 2026-01")
	}
	language := o.Language
	if language == "" {
		b := strings.TrimSuffix(strings.ToLower(f.Name), ".txt")
		language = b[strings.LastIndex(b, "-")+1:]
		if len(language) != 2 {
			return errors.New("the name of the file does not say its language; name it with -language, such as en")
		}
	}
	title := o.Title
	if title == "" {
		title = "ICD-11 MMS"
	}
	// Codes can be combined, as in 1A00&XN8P1. Such a code is not in the file, and not simply wrong;
	// whoever answers must see that from its & and /.
	if _, err := out.System(System{URL: icd11URL, Version: version, Title: title, Language: language, Content: "complete", Hierarchy: "is-a"}); err != nil {
		return err
	}
	if err := out.Stage("reading the entities", f.Size); err != nil {
		return err
	}
	// The titles say with "- - " how deep an entity is, and entities come after the one above them.
	var above []string
	return lines(s, f, quotedTab, []string{"Foundation URI", link, "Code", "BlockId", "Title", "ClassKind", "ChapterNo"}, func(r row) error {
		title, depth := r.get("Title"), 0
		for strings.HasPrefix(title, "- ") {
			title, depth = title[2:], depth+1
		}
		c := Concept{Code: strings.Clone(r.get("Code")), Display: strings.Clone(title)}
		switch strings.ToLower(r.get("ClassKind")) {
		case "category":
		case "block":
			c.Code, c.Place, c.Abstract = strings.Clone(r.get("BlockId")), true, true
			if c.Code == "" { // hundreds of blocks have no name, only a URI
				uri := r.get(link)
				c.Code = "Entity-" + uri[strings.LastIndex(uri, "/")+1:]
			}
		case "chapter":
			c.Code, c.Place, c.Abstract = "Chapter-"+r.get("ChapterNo"), true, true
		default:
			return errors.New("the ClassKind is not chapter, block or category")
		}
		if out.Has(c.Code) {
			return errors.New("the entity is there twice")
		}
		if depth > len(above) {
			return errors.New("the entity above this one is missing")
		}
		if err := out.Concept(c); err != nil {
			return err
		}
		// WHO wants code, title and URI kept together.
		for _, p := range []Property{{"uri", "uri", r.get(link)}, {"foundation", "uri", r.get("Foundation URI")}} {
			if p.Value != "" {
				p.Value = strings.Clone(p.Value)
				if err := out.Property(c.Code, p); err != nil {
					return err
				}
			}
		}
		above = append(above[:depth], c.Code)
		if depth > 0 {
			return out.Parent(c.Code, above[depth-1])
		}
		return nil
	})
}

// columns gives fn the names of the columns.
func columns(s *archive.Set, f archive.File, fn func([]string) error) error {
	r, err := s.Open(f)
	if err != nil {
		return err
	}
	defer r.Close()
	names, _, err := split(newReader(r), quotedTab)()
	if err != nil {
		return err
	}
	return fn(names)
}
