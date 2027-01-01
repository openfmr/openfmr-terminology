package answer

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A supplement adds names and properties to the codes of a code system, such as a translation. It never
// decides which codes exist, which are active, or what is under what: only the code system does.

// address is how a supplement is named in answers.
func (v Version) address() string { return strings.TrimSuffix(v.URL+"|"+v.Version, "|") }

// Use asks for supplements by their addresses. Without one of them there is no answer.
func (t *Tx) Use(addresses []string) error {
	for _, a := range addresses {
		url, version := splitVersion(a, "")
		if url == "" {
			return invalid("the address of a supplement is empty")
		}
		if _, err := t.Versions(url); err != nil {
			return err
		}
		var found []Version
		for _, v := range t.added[url] {
			if v.URL == url && (version == "" || v.Version == version || matches(v.Version, version)) {
				found = append(found, v)
			}
		}
		if len(found) == 0 {
			return missing("a supplement that is asked for is not loaded")
		}
		// A question can say which version of the supplement to use that a value set only names.
		if version == "" && slices.ContainsFunc(t.use, func(v Version) bool { return v.URL == url }) {
			continue
		}
		if one := newest(found); !slices.ContainsFunc(t.use, func(v Version) bool { return v.ID == one.ID }) {
			t.use = append(t.use, one)
		}
	}
	return nil
}

// useOf asks for the supplements that a value set, and those that it uses, say they need.
func (b *builder) useOf(s *set, seen map[*set]bool) error {
	if seen[s] || s.Compose == nil || len(seen) > maxParts {
		return nil
	}
	seen[s] = true
	for _, x := range s.Extension {
		if x.URL == "http://hl7.org/fhir/StructureDefinition/valueset-supplement" {
			if err := b.t.Use([]string{x.ValueCanonical}); err != nil {
				return needs(err)
			}
		}
	}
	for _, i := range slices.Concat(s.Compose.Include, s.Compose.Exclude) {
		for _, url := range i.ValueSet {
			inner, err := b.inner(url)
			var p *Problem
			if errors.As(err, &p) {
				continue // it is refused where it is used
			}
			if err != nil {
				return err
			}
			if err := b.useOf(inner, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// supplements returns those that add to v in this question: those that someone asked for, and global ones.
func (t *Tx) supplements(v Version) ([]Version, error) {
	if _, err := t.Versions(v.URL); err != nil {
		return nil, err
	}
	fits := func(s Version) bool {
		want := s.SupplementsVersion
		return want == "" || want == v.Version || matches(v.Version, want) || v.URL == snomed && edition(v.Version) == want
	}
	var all []Version
	for _, s := range t.use {
		if s.Supplements != v.URL {
			continue
		}
		if !fits(s) {
			return nil, missing("a supplement that is asked for is for another version of the code system")
		}
		all = append(all, s)
	}
	global := map[string]Version{}
	for _, s := range t.added[v.URL] {
		if s.Supplements != v.URL || !s.Global || !fits(s) || slices.ContainsFunc(t.use, func(u Version) bool { return u.URL == s.URL }) {
			continue
		}
		if have, ok := global[s.URL]; ok {
			s = newest([]Version{have, s})
		}
		global[s.URL] = s
	}
	for _, s := range global {
		all = append(all, s)
	}
	slices.SortFunc(all, func(a, b Version) int { return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.ID, b.ID)) })
	return all, nil
}

// inSupplement reports whether a supplement has a code, in use or not. Some add codes to their code
// system, and then nobody can say that such a code does not exist.
func (t *Tx) inSupplement(v Version, code string) (bool, error) {
	for _, s := range t.added[v.URL] {
		if s.Supplements != v.URL {
			continue
		}
		if c, err := t.find(s, "lower(code) = lower($3)", code); err != nil || c != nil {
			return c != nil, err
		}
	}
	return false, nil
}

// sameCode is the condition that the code of a supplement, s, is the code c of v.
func sameCode(v Version, s Version) string {
	if minds(v) {
		return fmt.Sprintf("s.version_id = %d AND s.code = c.code", s.ID)
	}
	return fmt.Sprintf("s.version_id = %d AND lower(s.code) = lower(c.code)", s.ID)
}

// addedNames adds the names from supplements, after those of the code system itself.
func (t *Tx) addedNames(v Version, concepts []int32, all map[int32][]Name) error {
	list, err := t.supplements(v)
	if err != nil {
		return err
	}
	for _, s := range list {
		rows, err := t.query(fmt.Sprintf(`SELECT c.id, n.language, n.kind, n.value, '{}'::text[], $2::text FROM concept_l%[1]d c JOIN concept_l%[2]d s ON %[3]s
			JOIN LATERAL (SELECT language, kind, value, 1 AS place FROM name_l%[2]d WHERE concept = s.id UNION ALL SELECT $3::text, '', s.display, 0 WHERE s.display <> '') n ON true
			WHERE c.id = ANY($1) ORDER BY c.id, n.place, n.language, n.kind, n.value`, v.LoadID, s.LoadID, sameCode(v, s)), concepts, s.address(), s.Language)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Name])
		if err != nil {
			return err
		}
		for _, n := range names {
			all[n.Concept] = append(all[n.Concept], n)
		}
	}
	return nil
}
