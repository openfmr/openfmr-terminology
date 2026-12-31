package source

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

type clamlRubric struct {
	Kind   string `xml:"kind,attr"`
	Labels []struct {
		Language string `xml:"http://www.w3.org/XML/1998/namespace lang,attr"`
		XML      string `xml:",innerxml"`
	} `xml:"Label"`
}

type clamlClass struct {
	Code  string `xml:"code,attr"`
	Kind  string `xml:"kind,attr"`
	Usage string `xml:"usage,attr"`
	Up    []struct {
		Code string `xml:"code,attr"`
	} `xml:"SuperClass"`
	ModifiedBy []struct {
		Code string `xml:"code,attr"`
	} `xml:"ModifiedBy"`
	Meta []struct {
		Name  string `xml:"name,attr"`
		Value string `xml:"value,attr"`
	} `xml:"Meta"`
	Rubrics []clamlRubric `xml:"Rubric"`
}

// ICD10 reads ICD-10 and its national variants from the format ClaML.
func ICD10(s *archive.Set, o Options, out Out) error {
	files := find(s, func(b string) bool { return strings.HasSuffix(b, ".xml") })
	if len(files) != 1 {
		return fmt.Errorf("one .xml file in the format ClaML is needed, and there are %d", len(files))
	}
	if o.URL == "" {
		return errors.New("national variants have addresses of their own, so name it with -url, such as http://hl7.org/fhir/sid/icd-10")
	}
	f := files[0]
	if err := out.Stage("reading the classes", f.Size); err != nil {
		return err
	}
	r, err := s.Open(f)
	if err != nil {
		return err
	}
	defer r.Close()
	wrap := func(err error) error { return fmt.Errorf("%s: %w", path.Base(f.Name), err) }
	d := xml.NewDecoder(newReader(r))
	d.CharsetReader = func(name string, r io.Reader) (io.Reader, error) {
		return nil, fmt.Errorf("the encoding %.20q is not supported; UTF-8 is needed", name)
	}
	title, version, language := o.Title, o.Version, o.Language
	var classes []clamlClass
	at := map[string]int{}
	root := ""
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return wrap(err)
		}
		e, ok := t.(xml.StartElement)
		if !ok {
			continue
		}
		if root == "" {
			if root = e.Name.Local; root != "ClaML" {
				return wrap(errors.New("it is not in the format ClaML"))
			}
			continue
		}
		switch e.Name.Local {
		case "Title":
			var x struct {
				Name    string `xml:"name,attr"`
				Version string `xml:"version,attr"`
				Text    string `xml:",chardata"`
			}
			if err := d.DecodeElement(&x, &e); err != nil {
				return wrap(err)
			}
			if version == "" {
				version = strings.TrimSpace(x.Version)
			}
			if title == "" {
				title = strings.TrimSpace(x.Text)
			}
			if title == "" {
				title = x.Name
			}
		case "Class":
			line, _ := d.InputPos()
			var c clamlClass
			if err := d.DecodeElement(&c, &e); err != nil {
				return wrap(err)
			}
			if _, twice := at[c.Code]; twice {
				return wrap(fmt.Errorf("line %d: the class is there twice", line))
			}
			if err := CheckCode(c.Code); err != nil {
				return wrap(fmt.Errorf("line %d: %w", line, err))
			}
			at[c.Code] = len(classes)
			classes = append(classes, c)
		}
	}
	if len(classes) == 0 {
		return wrap(errors.New("it has no classes"))
	}
	if version == "" {
		return errors.New("the file does not say which version this is; name it with -version, such as 2019")
	}
	if language == "" {
		for _, c := range classes {
			for _, r := range c.Rubrics {
				for _, l := range r.Labels {
					if language == "" {
						language = l.Language
					}
				}
			}
		}
	}

	// A modifier adds characters to codes, such as .0 to .9 for diabetes. Which ones are allowed where
	// has many exceptions, so codes made that way are unknown unless the file lists them.
	unsure, modified := []string{}, map[string]bool{}
	var has func(code string, steps int) bool
	has = func(code string, steps int) bool {
		if known, ok := modified[code]; ok {
			return known
		}
		i, ok := at[code]
		if !ok || steps > 100 {
			return false
		}
		yes := len(classes[i].ModifiedBy) > 0
		for _, up := range classes[i].Up {
			yes = yes || has(up.Code, steps+1)
		}
		modified[code] = yes
		return yes
	}
	for _, c := range classes {
		if c.Kind == "category" && has(c.Code, 0) {
			unsure = append(unsure, c.Code)
		}
	}
	slices.Sort(unsure)
	short := unsure[:0]
	for _, u := range unsure {
		if len(short) == 0 || !strings.HasPrefix(u, short[len(short)-1]) {
			short = append(short, u)
		}
	}
	if len(short) > 0 {
		out.Note("%d categories can have more characters that the file does not list one by one; such codes are answered with \"not known\", not with \"wrong\"", len(short))
	}
	if _, err := out.System(System{URL: o.URL, Version: version, Title: title, Language: language, Content: "complete", Hierarchy: "is-a", Unsure: short}); err != nil {
		return err
	}
	for _, c := range classes {
		concept := Concept{Code: c.Code, Abstract: c.Kind != "category"}
		var names []Name
		for _, r := range c.Rubrics {
			for _, l := range r.Labels {
				t, err := plain(l.XML)
				if err != nil {
					return wrap(err)
				}
				if t == "" {
					continue
				}
				if r.Kind == "preferred" && concept.Display == "" && (l.Language == "" || l.Language == language) {
					concept.Display = t
					continue
				}
				switch r.Kind {
				case "preferred", "preferredLong", "inclusion":
					names = append(names, Name{Language: l.Language, Kind: r.Kind, Text: t})
				}
			}
		}
		if err := out.Concept(concept); err != nil {
			return wrap(err)
		}
		for _, n := range names {
			if err := out.Name(c.Code, n); err != nil {
				return wrap(err)
			}
		}
		properties := []Property{{"kind", "code", c.Kind}, {"usage", "code", c.Usage}}
		for _, m := range c.Meta {
			properties = append(properties, Property{m.Name, "string", m.Value})
		}
		for _, p := range properties {
			if p.Code == "" || p.Value == "" {
				continue
			}
			if err := out.Property(c.Code, p); err != nil {
				return wrap(err)
			}
		}
	}
	for _, c := range classes {
		for _, up := range c.Up {
			if _, ok := at[up.Code]; !ok {
				return wrap(errors.New("a class is under one that is not in the file"))
			}
			if err := out.Parent(c.Code, up.Code); err != nil {
				return wrap(err)
			}
		}
	}
	return nil
}

// plain takes the text out of a label that can have elements in it.
func plain(s string) (string, error) {
	if !strings.ContainsAny(s, "<&") {
		return strings.Join(strings.Fields(s), " "), nil
	}
	d := xml.NewDecoder(strings.NewReader(s))
	var b strings.Builder
	for {
		t, err := d.Token()
		if err == io.EOF {
			return strings.Join(strings.Fields(b.String()), " "), nil
		}
		if err != nil {
			return "", err
		}
		switch x := t.(type) {
		case xml.CharData:
			b.Write(x)
		case xml.StartElement:
			if x.Name.Local == "Fragment" || x.Name.Local == "Para" {
				b.WriteByte(' ')
			}
		}
	}
}
