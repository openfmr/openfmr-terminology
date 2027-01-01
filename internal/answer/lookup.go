package answer

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	snomedSynonym    = "900000000000013009"
	snomedFullName   = "900000000000003001"
	snomedDefinition = "900000000000550004"
	snomedGroup      = "609096000" // a role group, as the FHIR rules for SNOMED CT use it
	maxChildren      = 1000
)

// Name is a text of a code.
type Name struct {
	Concept              int32
	Language, Kind, Text string
	Preferred            []string
	Source               string // the supplement that it is from, or ""
}

// names returns the texts of codes, also those from supplements.
func (t *Tx) names(v Version, concepts []int32) (map[int32][]Name, error) {
	rows, err := t.query(fmt.Sprintf("SELECT concept, language, kind, value, coalesce(preferred, '{}'), '' FROM name_l%d WHERE load_id = $1 AND concept = ANY($2) ORDER BY concept, language, kind, value", v.LoadID), v.LoadID, concepts)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Name])
	all := map[int32][]Name{}
	for _, n := range list {
		all[n.Concept] = append(all[n.Concept], n)
	}
	if err != nil {
		return nil, err
	}
	return all, t.addedNames(v, concepts, all)
}

var languageTag = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*$`)

// Languages reads a list of languages, the best one first, such as "es-MX, es, en;q=0.5".
func Languages(s string) ([]string, error) {
	var list []string
	for one := range strings.SplitSeq(s, ",") {
		one, _, _ = strings.Cut(one, ";")
		if one = strings.TrimSpace(one); one == "" || one == "*" {
			continue
		}
		if !languageTag.MatchString(one) || len(list) == 10 {
			return nil, invalid("the language is not valid")
		}
		list = append(list, one)
	}
	return list, nil
}

func sameLanguage(have, want string) bool {
	if have == "" {
		return false
	}
	first := func(s string) string { a, _, _ := strings.Cut(s, "-"); return a }
	return strings.EqualFold(have, want) || strings.EqualFold(have, first(want)) || strings.EqualFold(first(have), want)
}

// display chooses the text to show in the first language that there is one for. If there is none, it is
// the usual display. In the same language, a supplement comes after the code system itself.
func display(v Version, usual string, names []Name, languages []string) string {
	kind := func(n Name) int {
		switch n.Kind {
		case "definition", snomedDefinition, "inclusion", "consumer":
			return 0
		case snomedSynonym:
			if len(n.Preferred) > 0 {
				return 5
			}
			return 2
		case "display", "preferred":
			return 4
		case "short", snomedFullName:
			return 1
		}
		return 3
	}
	rank := func(n Name) int {
		if k := kind(n); k > 0 && n.Source == "" {
			return k + 10
		} else {
			return k
		}
	}
	for _, want := range languages {
		// A SNOMED CT language reference set, as in en-x-sctlang-90000000-00005080-04.
		_, set, dialect := strings.Cut(strings.ToLower(want), "-x-sctlang-")
		set = strings.ReplaceAll(set, "-", "")
		if !dialect && usual != "" && sameLanguage(v.Language, want) {
			return usual
		}
		best := Name{}
		for _, n := range names {
			if dialect && (n.Kind != snomedSynonym || !slices.Contains(n.Preferred, set)) || !dialect && !sameLanguage(n.Language, want) || rank(n) == 0 {
				continue
			}
			if best.Text == "" || rank(n) > rank(best) {
				best = n
			}
		}
		if best.Text != "" {
			return best.Text
		}
	}
	return usual
}

// Property is a fact about a code. Kind is a FHIR type. Those in a group belong together.
type Property struct {
	Code, Kind, Value string
	Display           string // of a value that is a code
	Group             int
}

// Details are all that is known about a code.
type Details struct {
	Concept    Concept
	Version    Version
	Display    string
	Names      []Name
	Properties []Property
	// Supplements are the addresses of those that were used.
	Supplements []string
}

// Lookup finds what is known about a code. Without wanted, it leaves out the codes one step below,
// because there can be many.
func (t *Tx) Lookup(url, version, code string, languages, wanted []string) (Details, error) {
	v, err := t.resolve(url, version)
	if err != nil {
		return Details{}, err
	}
	supplements, err := t.supplements(v)
	if err != nil {
		return Details{}, err
	}
	c, err := t.lookup(v, version != "", code)
	if err != nil {
		return Details{}, err
	}
	if c == nil {
		return Details{}, missing("this code does not exist in this version of the code system")
	}
	attribute := func(p string) bool { return v.URL == snomed && strings.Trim(p, "0123456789") == "" }
	for _, p := range wanted {
		if !slices.Contains([]string{"name", "system", "version", "display", "designation", "definition", "inactive", "parent", "child"}, p) &&
			!slices.Contains(v.Properties, p) && !attribute(p) && !slices.ContainsFunc(supplements, func(s Version) bool { return slices.Contains(s.Properties, p) }) {
			return Details{}, unsupported("this code system has no property with one of these names")
		}
	}
	want := func(p string) bool { return len(wanted) == 0 && p != "child" || slices.Contains(wanted, p) }
	if c.made != nil { // the files say nothing about it
		text, err := t.Display(Result{Concept: c, Version: v}, languages)
		return Details{Concept: *c, Version: v, Display: text}, err
	}
	all, err := t.names(v, []int32{c.ID})
	if err != nil {
		return Details{}, err
	}
	d := Details{Concept: *c, Version: v, Display: display(v, c.Display, all[c.ID], languages)}
	for _, s := range supplements {
		d.Supplements = append(d.Supplements, s.address())
	}
	if want("designation") || want("definition") {
		for _, n := range all[c.ID] {
			isDefinition := n.Kind == "definition" || n.Kind == snomedDefinition
			if want("designation") || isDefinition {
				d.Names = append(d.Names, n)
			}
		}
	}
	if want("inactive") {
		d.Properties = append(d.Properties, Property{Code: "inactive", Kind: "boolean", Value: fmt.Sprint(c.Inactive)})
	}

	add := func(sql string, args ...any) error {
		// LOAD stands for the tables of this load.
		rows, err := t.query(strings.ReplaceAll(sql, "LOAD", fmt.Sprint(v.LoadID)), args...)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Property])
		for _, p := range list {
			if want(p.Code) || p.Group > 0 && want(snomedGroup) {
				d.Properties = append(d.Properties, p)
			}
		}
		return err
	}
	// inactive, parent and child come from where they are used, so that they agree with other answers.
	if err := add("SELECT code, kind, value, '', 0 FROM property_lLOAD WHERE load_id = $1 AND concept = $2 AND code NOT IN ('inactive', 'parent', 'child') ORDER BY code, value", v.LoadID, c.ID); err != nil {
		return Details{}, err
	}
	for _, s := range supplements {
		own := slices.Clone(d.Properties)
		if err := add(fmt.Sprintf(`SELECT p.code, p.kind, p.value, '', 0 FROM concept_lLOAD c JOIN concept_l%[1]d s ON %[2]s JOIN property_l%[1]d p ON p.concept = s.id
			WHERE c.id = $1 AND p.code NOT IN ('inactive', 'parent', 'child') ORDER BY p.code, p.value`, s.LoadID, sameCode(v, s)), c.ID); err != nil {
			return Details{}, err
		}
		added := slices.DeleteFunc(d.Properties[len(own):], func(p Property) bool { return slices.Contains(own, p) })
		d.Properties = append(own, added...)
	}
	if want("parent") {
		if err := add("SELECT 'parent', 'code', c.code, c.display, 0 FROM parent_lLOAD p JOIN concept_lLOAD c ON c.load_id = $1 AND c.id = p.parent WHERE p.load_id = $1 AND p.child = $2 ORDER BY c.code", v.LoadID, c.ID); err != nil {
			return Details{}, err
		}
	}
	if want("child") {
		before := len(d.Properties)
		if err := add("SELECT 'child', 'code', c.code, c.display, 0 FROM parent_lLOAD p JOIN concept_lLOAD c ON c.load_id = $1 AND c.id = p.child WHERE p.load_id = $1 AND p.parent = $2 ORDER BY c.code LIMIT $3", v.LoadID, c.ID, maxChildren+1); err != nil {
			return Details{}, err
		}
		if len(d.Properties)-before > maxChildren {
			return Details{}, &Problem{422, "too-costly", "too many codes are one step below this one; list them with $expand", ""}
		}
	}
	if v.URL == snomed {
		err := add(`SELECT k.code, CASE WHEN r.target IS NOT NULL THEN 'code' WHEN r.value LIKE '#%' THEN 'decimal' WHEN r.value IN ('true', 'false') THEN 'boolean' ELSE 'string' END,
				CASE WHEN r.target IS NOT NULL THEN o.code ELSE trim(BOTH '"' FROM ltrim(r.value, '#')) END, coalesce(o.display, ''), r.grp
			FROM relation_lLOAD r JOIN concept_lLOAD k ON k.load_id = $1 AND k.id = r.type LEFT JOIN concept_lLOAD o ON o.load_id = $1 AND o.id = r.target
			WHERE r.load_id = $1 AND r.source = $2 ORDER BY r.grp, k.code, 3`, v.LoadID, c.ID)
		if err != nil {
			return Details{}, err
		}
	}
	slices.SortStableFunc(d.Properties, func(a, b Property) int { return cmp.Compare(a.Group, b.Group) })
	return d, nil
}

// addURIs finds the URIs of ICD-11, because WHO wants code, title and URI kept together.
func (t *Tx) addURIs(v Version, concepts []int32) (map[int32]string, error) {
	all := map[int32]string{}
	if v.URL != icd11 || len(concepts) == 0 {
		return all, nil
	}
	rows, err := t.query(fmt.Sprintf("SELECT concept, value FROM property_l%d WHERE load_id = $1 AND concept = ANY($2) AND code = 'uri'", v.LoadID), v.LoadID, concepts)
	if err != nil {
		return nil, err
	}
	var id int32
	var uri string
	_, err = pgx.ForEachRow(rows, []any{&id, &uri}, func() error { all[id] = uri; return nil })
	return all, err
}

// URI returns the URI of an ICD-11 code, or "".
func (t *Tx) URI(r Result) (string, error) {
	if r.Concept == nil {
		return "", nil
	}
	all, err := t.addURIs(r.Version, []int32{r.Concept.ID})
	return all[r.Concept.ID], err
}
