package answer

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/source"
)

// Translate says what to translate. Without URL, all maps that fit are used.
type Translate struct {
	URL, MapVersion       string
	System, Version, Code string
	SourceSet, TargetSet  string // the value sets that the map must be for
	TargetSystem          string // the code system in which matches are wanted
	Reverse               bool   // which codes are mapped to this one
}

// Match is one translation.
type Match struct {
	Equivalence     string // "" if the map does not say
	System, Version string
	Code, Display   string // Code is empty if the map says that there is no match
	Map, Comment    string
	Products        []source.Product
}

// Translation is a certain answer.
type Translation struct {
	Yes     bool
	Why     string
	Matches []Match
}

type loadedMap struct {
	Load, ID                                    int32
	URL, Version, SourceSet, TargetSet, Refused string
	Groups                                      []source.MapGroup
}

func (m loadedMap) address() string {
	if refset, ok := strings.CutPrefix(m.URL, source.SNOMEDMap); ok {
		return m.Version + "?fhir_cm=" + refset
	}
	return strings.TrimSuffix(m.URL+"|"+m.Version, "|")
}

// none says that a match is a statement that there is no match.
func (m Match) none() bool { return m.Equivalence == "unmatched" || m.Equivalence == "disjoint" }

// turned is how close a match is when it is read from the other side.
var turned = map[string]string{"wider": "narrower", "narrower": "wider", "subsumes": "specializes", "specializes": "subsumes"}

// Translate translates a code. "No" means that the maps were understood, and none has a match.
func (t *Tx) Translate(a Translate) (Translation, error) {
	if a.System == "" || a.Code == "" || len(a.Code) > 1000 {
		return Translation{}, invalid("give the code that is to be translated, and its code system")
	}
	if a.Reverse && (a.SourceSet != "" || a.TargetSet != "") {
		return Translation{}, unsupported("source and target can't be used together with reverse")
	}
	maps, err := t.maps(a)
	if err != nil {
		return Translation{}, err
	}
	// The code as the code system writes it, if that is loaded.
	known, err := t.Exists(a.System, a.Version, a.Code)
	var p *Problem
	if err != nil && !errors.As(err, &p) {
		return Translation{}, err
	}
	gone := err == nil && !known.Yes
	var all Translation
	var doubt error
	for _, m := range maps {
		r, err := t.translate(a, m, known, gone)
		if errors.As(err, &p) {
			if p.Code == "too-costly" {
				return Translation{}, err
			}
			doubt = err
			continue
		}
		if err != nil {
			return Translation{}, err
		}
		all.Yes = all.Yes || r.Yes
		all.Matches = append(all.Matches, r.Matches...)
	}
	switch {
	case len(all.Matches) > MaxPage:
		return Translation{}, tooMany
	case all.Yes:
		if doubt != nil {
			all.Why = "there can be more matches, in maps that could not be used"
		}
		return all, nil
	case doubt != nil:
		return Translation{}, doubt
	case gone:
		all.Why = "this code does not exist in its code system"
	case len(all.Matches) > 0:
		all.Why = "the map says that there is no match"
	default:
		all.Why = "no loaded map that fits has a match for this code"
	}
	return all, nil
}

var tooMany = &Problem{422, "too-costly", fmt.Sprintf("there are more than %d matches", MaxPage), ""}

// maps finds the maps that fit. Of each, one version answers.
func (t *Tx) maps(a Translate) ([]loadedMap, error) {
	const columns = "SELECT load_id, id, url, version, source_set, target_set, refused, groups FROM concept_map WHERE "
	collect := func(where string, args ...any) ([]loadedMap, error) {
		rows, err := t.query(columns+where+" ORDER BY url, load_id DESC, id", args...)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[loadedMap])
		if err != nil {
			return nil, err
		}
		return t.sentMaps(a, list)
	}
	fits := func(m loadedMap) bool {
		same := func(want, have string) bool {
			want, _, _ = strings.Cut(want, "|")
			have, _, _ = strings.Cut(have, "|")
			return want == "" || want == have
		}
		return same(a.SourceSet, m.SourceSet) && same(a.TargetSet, m.TargetSet)
	}
	if base, refset, ok := strings.Cut(a.URL, "?fhir_cm="); ok && (base == snomed || isVersion(base)) {
		version := a.MapVersion
		if base != snomed {
			if version != "" && version != base {
				return nil, invalid("the address and the version of the map don't agree")
			}
			version = base
		}
		v, err := t.resolve(snomed, version)
		if err != nil {
			return nil, err
		}
		if !v.Mapped {
			return nil, notKnown("this version of SNOMED CT was loaded before this server could translate; load it again")
		}
		list, err := collect("load_id = $1 AND md5(url) = md5($2) AND url = $2", v.LoadID, source.SNOMEDMap+refset)
		if err != nil {
			return nil, err
		}
		if list = slices.DeleteFunc(list, func(m loadedMap) bool { return !fits(m) }); len(list) == 0 {
			return nil, missing("this map is not in the loaded version of SNOMED CT")
		}
		return list, nil
	}
	if a.URL != "" {
		url, version := splitVersion(a.URL, a.MapVersion)
		list, err := collect("md5(url) = md5($1) AND url = $1 AND ($2 = '' OR version = $2)", url, version)
		if err != nil {
			return nil, err
		}
		if version != "" {
			list = slices.DeleteFunc(list, func(m loadedMap) bool { return m.Version != version })
		}
		if len(list) == 0 {
			var old bool
			if err := t.row("SELECT EXISTS (SELECT FROM resource WHERE type = 'ConceptMap' AND md5(url) = md5($1) AND url = $1 AND ($2 = '' OR version = $2))", url, version).Scan(&old); err != nil {
				return nil, err
			}
			if old {
				return nil, notKnown("this map was loaded before this server could translate; load it again")
			}
			return nil, missing("this map is not loaded")
		}
		if list = slices.DeleteFunc(latest(list), func(m loadedMap) bool { return !fits(m) }); len(list) == 0 {
			return nil, missing("this map is for other value sets than the ones that were named")
		}
		return list, nil
	}
	side := "source"
	if a.Reverse {
		side = "target"
	}
	key, _ := json.Marshal([]map[string]string{{side: a.System}})
	list, err := collect("groups @> $1::text::jsonb", string(key))
	if err != nil {
		return nil, err
	}
	var own, others []loadedMap
	for _, m := range list {
		if !fits(m) {
			continue
		}
		if strings.HasPrefix(m.URL, source.SNOMEDMap) {
			own = append(own, m)
		} else {
			others = append(others, m)
		}
	}
	others = latest(others)
	if len(own) > 0 { // these are only from the version of SNOMED CT that answers
		named := ""
		if a.System == snomed {
			named = a.Version
		}
		v, err := t.resolve(snomed, named)
		if err != nil {
			return nil, err
		}
		for _, m := range own {
			if m.Load == v.LoadID {
				others = append(others, m)
			}
		}
	}
	if len(others) == 0 {
		return nil, missing("no map is loaded that fits")
	}
	return others, nil
}

// latest keeps the newest version of each map. If one is there twice, it is the same in both.
func latest(list []loadedMap) []loadedMap {
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b loadedMap) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), compare(b.Version, a.Version))
	})
	return slices.CompactFunc(list, func(a, b loadedMap) bool { return a.URL == b.URL })
}

func (t *Tx) translate(a Translate, m loadedMap, known Result, gone bool) (Translation, error) {
	if m.Refused != "" {
		return Translation{}, unsupported(m.Refused)
	}
	var doubt error
	side, other := "code", "target"
	if a.Reverse {
		side, other = other, side
	}
	groups := map[int32]source.MapGroup{} // turned, so that Source is where the code is from
	for i, g := range m.Groups {
		if a.Reverse {
			g.Source, g.SourceVersion, g.Target, g.TargetVersion = g.Target, g.TargetVersion, g.Source, g.SourceVersion
		}
		switch {
		case g.Source != "" && g.Source != a.System, a.TargetSystem != "" && g.Target != "" && g.Target != a.TargetSystem:
		case g.Source == "" || a.TargetSystem != "" && g.Target == "":
			doubt = notKnown("the map does not say which code systems it is for")
		case a.Version != "" && g.SourceVersion != "" && a.Version != g.SourceVersion && edition(g.SourceVersion) != a.Version:
			doubt = notKnown("the map is for another version of the code system than the one that was named")
		default:
			groups[int32(i)] = g
		}
	}
	type row struct {
		Group                                       int32
		Code, Target, Display, Equivalence, Comment string
		Depends                                     bool
		Products                                    []source.Product
	}
	rows, err := t.query(fmt.Sprintf(`SELECT grp, %s, %s, display, equivalence, comment, depends, coalesce(products, '[]') FROM mapping_l%d
		WHERE load_id = $1 AND map = $2 AND lower(%s) = lower($3) ORDER BY grp, 3, equivalence LIMIT %d`, side, other, m.Load, side, MaxPage+1), m.Load, m.ID, a.Code)
	if err != nil {
		return Translation{}, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return Translation{}, err
	}
	if len(list) > MaxPage {
		return Translation{}, tooMany
	}
	var r Translation
	for i, g := range m.Groups { // in the order of the map
		i := int32(i)
		if _, ok := groups[i]; !ok {
			continue
		}
		var mine, similar []row
		for _, x := range list {
			switch {
			case x.Group != i:
			case x.Code == a.Code || known.Yes && x.Code == known.Concept.Code:
				mine = append(mine, x)
			default:
				similar = append(similar, x)
			}
		}
		if len(mine) == 0 && len(similar) > 0 {
			switch s := known.Version.CaseSensitive; {
			case s == nil:
				doubt = notKnown("the map has the code with other capital letters, and it is not known whether they matter")
				continue
			case !*s:
				mine = similar
			}
		}
		to := groups[i]
		if len(mine) == 0 && !gone && g.Unmapped != "" {
			one := Match{System: to.Target, Version: to.TargetVersion, Map: m.address(), Comment: "the map does not have this code, and says what to use then"}
			switch {
			case a.Reverse:
				doubt = unsupported("the map also has matches for codes that it does not list, and these can't be read in reverse")
				continue
			case g.Unmapped == "provided":
				one.Code = a.Code
			case g.Unmapped == "fixed":
				one.Code, one.Display = g.Code, g.Display
			default:
				doubt = unsupported("the map uses another map for this code, which is not supported")
				continue
			}
			r.Matches = append(r.Matches, one)
		}
		for _, x := range mine {
			if x.Depends {
				return Translation{}, unsupported("the match depends on other facts, which this server does not support")
			}
			one := Match{Equivalence: x.Equivalence, System: to.Target, Version: to.TargetVersion, Code: x.Target, Display: x.Display, Map: m.address(), Comment: x.Comment, Products: x.Products}
			if a.Reverse {
				if one.none() {
					continue
				}
				if e, ok := turned[one.Equivalence]; ok {
					one.Equivalence = e
				}
				one.Display, one.Products = "", nil // they belong to the other side
			}
			if one.Code != "" || one.none() {
				r.Matches = append(r.Matches, one)
			}
		}
	}
	r.Yes = slices.ContainsFunc(r.Matches, func(x Match) bool { return !x.none() })
	if !r.Yes && doubt != nil {
		return Translation{}, doubt
	}
	return r, t.nameMatches(r.Matches)
}

// nameMatches adds the names of codes from loaded code systems, if the map has none.
func (t *Tx) nameMatches(list []Match) error {
	codes := map[[2]string][]string{}
	for _, m := range list {
		if m.Display == "" && m.Code != "" && m.System != "" {
			key := [2]string{m.System, m.Version}
			codes[key] = append(codes[key], m.Code)
		}
	}
	for from, wanted := range codes {
		v, err := t.resolve(from[0], from[1])
		var p *Problem
		if errors.As(err, &p) {
			continue // no name is better than one from another version
		}
		if err != nil {
			return err
		}
		rows, err := t.query(fmt.Sprintf("SELECT code, display FROM concept_l%d WHERE load_id = $1 AND version_id = $2 AND code = ANY($3)", v.LoadID), v.LoadID, v.ID, wanted)
		if err != nil {
			return err
		}
		names := map[string]string{}
		var code, name string
		if _, err := pgx.ForEachRow(rows, []any{&code, &name}, func() error { names[code] = name; return nil }); err != nil {
			return err
		}
		for i, m := range list {
			if m.Display == "" && m.System == from[0] && m.Version == from[1] {
				list[i].Display = names[m.Code]
			}
		}
	}
	return nil
}
