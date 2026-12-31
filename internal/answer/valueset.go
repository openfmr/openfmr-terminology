package answer

import (
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/words"
)

// set is a ValueSet, as far as it is needed to work out its codes.
type set struct {
	URL, Version, Name, Title, Status string
	Compose                           *struct {
		Include, Exclude  []include
		Inactive          *bool
		LockedDate        string
		ModifierExtension []json.RawMessage
	}
	ModifierExtension []json.RawMessage

	implicit bool // its address says what is in it
}

type include struct {
	System, Version   string
	Concept           []struct{ Code string }
	Filter            []filter
	ValueSet          []string
	ModifierExtension []json.RawMessage
}

type filter struct{ Property, Op, Value string }

const (
	maxDepth = 20
	maxParts = 5000 // of all sets that one question needs
)

func splitVersion(url, version string) (string, string) {
	if strings.Contains(url, eclMark) { // there, | is around the names of concepts
		return url, version
	}
	if u, v, ok := strings.Cut(url, "|"); ok {
		return u, v
	}
	return url, version
}

// findSets finds the loaded versions of a value set, the newest first.
func (t *Tx) findSets(url, version string) ([]*set, error) {
	url, version = splitVersion(url, version)
	key := url + "|" + version
	if list, ok := t.sets[key]; ok {
		return list, nil
	}
	if s, err := implicit(url); err != nil || s != nil {
		return []*set{s}, err
	}
	rows, err := t.tx.Query(t.ctx, "SELECT DISTINCT body FROM resource WHERE type = 'ValueSet' AND md5(url) = md5($1) AND url = $1 AND ($2 = '' OR version = $2)", url, version)
	if err != nil {
		return nil, err
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var list []*set
	for _, b := range bodies {
		s := &set{}
		if json.Unmarshal([]byte(b), s) != nil {
			return nil, unsupported("the value set is not valid")
		}
		list = append(list, s)
	}
	if len(list) == 0 {
		return nil, missing("this value set is not loaded")
	}
	slices.SortStableFunc(list, func(a, b *set) int { return compare(b.Version, a.Version) })
	t.sets[key] = list
	return list, nil
}

// implicit makes the value sets that SNOMED CT and LOINC define by an address. It returns nil if the
// address is not one of these.
func implicit(url string) (*set, error) {
	one := include{}
	switch base, query, ok := strings.Cut(url, "?"); {
	case ok && (base == snomed || strings.HasPrefix(base, snomed+"/")):
		one.System = snomed
		if base != snomed {
			one.Version = base
		}
		what, isSet := strings.CutPrefix(query, "fhir_vs")
		kind, value, _ := strings.Cut(strings.TrimPrefix(what, "="), "/")
		switch {
		case !isSet || what != "" && what[0] != '=':
			return nil, nil
		case what == "":
		case kind == "isa" && value != "":
			one.Filter = []filter{{"concept", "is-a", value}}
		case kind == "refset" && value != "":
			one.Filter = []filter{{"concept", "in", value}}
		case kind == "refset":
			one.Filter = []filter{{"concept", "is a reference set", ""}}
		case kind == "ecl":
			// It is encoded in the address, but some send it as it is.
			if plain, err := neturl.PathUnescape(value); err == nil {
				value = plain
			}
			if _, err := parseECL(value); err != nil {
				return nil, err
			}
			one.Filter = []filter{{"constraint", "=", value}}
		default:
			return nil, unsupported("this kind of SNOMED CT value set is not supported yet")
		}
	case url == loinc+"/vs":
		one.System = loinc
	case strings.HasPrefix(url, loinc+"/vs/LL"):
		one.System, one.Filter = loinc, []filter{{"concept", "answers", strings.TrimPrefix(url, loinc+"/vs/")}}
	case strings.HasPrefix(url, loinc+"/vs/LP"):
		one.System, one.Filter = loinc, []filter{{"concept", "is-a", strings.TrimPrefix(url, loinc+"/vs/")}}
	default:
		return nil, nil
	}
	s, err := whole(one)
	if err == nil {
		s.URL = url
	}
	return s, err
}

// whole makes a value set with one part.
func whole(one include) (*set, error) {
	s := &set{Status: "active", implicit: true}
	if err := json.Unmarshal([]byte(`{"include": []}`), &s.Compose); err != nil {
		return nil, err
	}
	s.Compose.Include = []include{one}
	return s, nil
}

// builder turns a value set into a condition in SQL on the table concept c, for one version of a code
// system at a time. $validate-code and $expand both use this condition, so they can't disagree.
//
// It names the tables of the load, such as above_l7, and not above. PostgreSQL has numbers about these
// to choose a fast way, and can answer from the index alone.
type builder struct {
	t       *Tx
	args    []any
	parts   int
	partial bool // it needs facts that may be missing, because not all codes are loaded
}

func (b *builder) arg(v any) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args))
}

func (b *builder) check(s *set, path []*set) error {
	switch {
	case slices.Contains(path, s):
		return unsupported("the value set contains itself")
	case len(path) >= maxDepth:
		return unsupported("the value sets are nested too deeply")
	case s.Compose == nil || len(s.Compose.Include) == 0:
		return unsupported("the value set does not say how its codes are chosen")
	case s.Compose.LockedDate != "":
		return unsupported("the value set is locked to a date, which is not supported")
	case len(s.ModifierExtension)+len(s.Compose.ModifierExtension) > 0:
		return unsupported("the value set has an extension that changes its meaning")
	}
	for _, i := range slices.Concat(s.Compose.Include, s.Compose.Exclude) {
		if b.parts++; b.parts > maxParts {
			return unsupported("the value set has too many parts")
		}
		if len(i.ModifierExtension) > 0 {
			return unsupported("the value set has an extension that changes its meaning")
		}
		if i.System == "" && (len(i.ValueSet) == 0 || len(i.Concept)+len(i.Filter) > 0) || len(i.Concept) > 0 && len(i.Filter) > 0 {
			return unsupported("the value set has a part that is not valid")
		}
	}
	return nil
}

type origin struct {
	version Version
	named   bool     // the value set names this version
	listed  []string // codes that the value set names one by one
}

// sources finds the versions from which a value set takes its codes. With system, only of that one.
func (b *builder) sources(s *set, system string, path []*set) ([]*origin, error) {
	if err := b.check(s, path); err != nil {
		return nil, err
	}
	var all []*origin
	add := func(x *origin) {
		for _, have := range all {
			if have.version.ID == x.version.ID {
				have.named = have.named && x.named
				have.listed = append(have.listed, x.listed...)
				return
			}
		}
		all = append(all, x)
	}
	for _, i := range s.Compose.Include {
		if i.System != "" {
			if system != "" && i.System != system {
				continue
			}
			v, err := b.t.resolve(i.System, i.Version)
			if err != nil {
				return nil, needs(err)
			}
			x := &origin{version: v, named: i.Version != ""}
			for _, c := range i.Concept {
				x.listed = append(x.listed, c.Code)
			}
			add(x)
			continue
		}
		// Codes must be in all of these sets, so the first one has all that matter.
		inner, err := b.inner(i.ValueSet[0])
		if err != nil {
			return nil, err
		}
		more, err := b.sources(inner, system, append(path, s))
		if err != nil {
			return nil, err
		}
		for _, x := range more {
			add(x)
		}
	}
	return all, nil
}

func (b *builder) inner(url string) (*set, error) {
	list, err := b.t.findSets(url, "")
	if err != nil {
		return nil, needs(err)
	}
	if len(list) > 1 {
		return nil, notKnown("the value set uses another one, of which several versions are loaded, and does not say which")
	}
	return list[0], nil
}

// needs says that something is missing that the value set needs. The value set itself is there, so this
// is not "not found".
func needs(err error) error {
	var p *Problem
	if errors.As(err, &p) && p.Status == 404 {
		return notKnown("the value set needs something else: " + p.Text)
	}
	return err
}

// set returns the condition for the codes of v that are in s.
func (b *builder) set(s *set, v Version, path []*set) (string, error) {
	if err := b.check(s, path); err != nil {
		return "", err
	}
	path = append(path[:len(path):len(path)], s)
	parts := func(list []include) (string, error) {
		var any []string
		for _, i := range list {
			one, err := b.include(i, v, path)
			if err != nil {
				return "", err
			}
			if one != "false" {
				any = append(any, one)
			}
		}
		if len(any) == 0 {
			return "false", nil
		}
		return "(" + strings.Join(any, " OR ") + ")", nil
	}
	in, err := parts(s.Compose.Include)
	if err != nil {
		return "", err
	}
	out, err := parts(s.Compose.Exclude)
	if err != nil {
		return "", err
	}
	if out != "false" {
		in = "(" + in + " AND NOT " + out + ")"
	}
	if s.Compose.Inactive != nil && !*s.Compose.Inactive {
		in = "(" + in + " AND NOT c.inactive)"
	}
	return in, nil
}

func (b *builder) include(i include, v Version, path []*set) (string, error) {
	all := []string{"true"}
	if i.System != "" {
		if i.System != v.URL {
			return "false", nil
		}
		from, err := b.t.resolve(i.System, i.Version)
		if err != nil {
			return "", needs(err)
		}
		if from.ID != v.ID {
			return "false", nil
		}
		if len(i.Concept) > 0 {
			var codes []string
			column, change := "c.code", func(s string) string { return s }
			if v.CaseSensitive == nil || !*v.CaseSensitive {
				column, change = "lower(c.code)", strings.ToLower
			}
			for _, c := range i.Concept {
				codes = append(codes, change(c.Code))
			}
			all = append(all, column+" = ANY("+b.arg(codes)+")")
		}
		for _, f := range i.Filter {
			one, err := b.filter(f, v)
			if err != nil {
				return "", err
			}
			all = append(all, one)
		}
	}
	for _, url := range i.ValueSet {
		inner, err := b.inner(url)
		if err != nil {
			return "", err
		}
		one, err := b.set(inner, v, path)
		if err != nil {
			return "", err
		}
		all = append(all, one)
	}
	return "(" + strings.Join(all, " AND ") + ")", nil
}

func (b *builder) filter(f filter, v Version) (string, error) {
	b.partial = b.partial || v.Content != "complete"
	no := unsupported("the value set has a filter that is not supported")
	if v.URL == snomed && f.Property == "constraint" && f.Op == "=" {
		return b.ecl(f.Value, v)
	}
	concept := f.Property == "concept" || f.Property == "code"
	// code finds the code in the filter. A set made with a code that is not there can't be understood.
	code := func() (int32, error) {
		c, err := b.t.find(v, "code = $3", f.Value)
		if err == nil && c == nil {
			err = notKnown("the value set is made with a code that is not in the loaded version of the code system")
		}
		if err != nil {
			return 0, err
		}
		return c.ID, nil
	}
	// is-a and the like. EXISTS lets PostgreSQL choose the fast way both for one code and for all.
	tree := func(format string) (string, error) {
		if v.Hierarchy != "is-a" {
			return "", unsupported("the value set needs to know which code is under which, and the files of this code system don't say that")
		}
		id, err := code()
		if err != nil {
			return "", err
		}
		return strings.NewReplacer("LOAD", fmt.Sprint(v.LoadID), "CODE", fmt.Sprint(id)).Replace(format), nil
	}
	// Each code is also under itself in this table.
	const under = "EXISTS (SELECT FROM above_lLOAD a WHERE a.ancestor = CODE AND a.concept = c.id)"
	switch {
	case concept && f.Op == "is-a":
		return tree(under)
	case concept && f.Op == "descendent-of":
		return tree("(c.id <> CODE AND " + under + ")")
	case concept && f.Op == "is-not-a":
		return tree("NOT " + under)
	case concept && f.Op == "generalizes":
		return tree("EXISTS (SELECT FROM above_lLOAD a WHERE a.concept = CODE AND a.ancestor = c.id)")
	case f.Property == "ancestor" && f.Op == "=":
		return tree("(c.id <> CODE AND " + under + ")")
	case f.Property == "parent" && f.Op == "=":
		return tree("EXISTS (SELECT FROM parent_lLOAD p WHERE p.parent = CODE AND p.child = c.id)")
	case f.Property == "child" && f.Op == "=":
		return tree("EXISTS (SELECT FROM parent_lLOAD p WHERE p.child = CODE AND p.parent = c.id)")
	case concept && f.Op == "=":
		return "c.code = " + b.arg(f.Value), nil
	case concept && f.Op == "is a reference set":
		return fmt.Sprintf("EXISTS (SELECT FROM member_l%d m WHERE m.refset = c.id)", v.LoadID), nil
	case concept && f.Op == "in" && v.URL == snomed:
		id, err := code()
		if err != nil {
			return "", err
		}
		var any bool
		if err := b.t.tx.QueryRow(b.t.ctx, "SELECT EXISTS (SELECT FROM member WHERE load_id = $1 AND refset = $2)", v.LoadID, id).Scan(&any); err != nil {
			return "", err
		}
		if !any {
			return "", notKnown("the value set uses a reference set that has no members in the loaded release")
		}
		return fmt.Sprintf("EXISTS (SELECT FROM member_l%d m WHERE m.refset = %d AND m.concept = c.id)", v.LoadID, id), nil
	case concept && f.Op == "answers":
		id, err := code()
		if err != nil {
			return "", err
		}
		const answers = "SELECT FROM property_l%d p WHERE p.concept = %d AND p.code = 'answer'"
		var any bool
		if err := b.t.tx.QueryRow(b.t.ctx, fmt.Sprintf("SELECT EXISTS ("+answers+")", v.LoadID, id)).Scan(&any); err != nil {
			return "", err
		}
		if !any {
			return "", notKnown("the files don't say which answers this list has")
		}
		return fmt.Sprintf("EXISTS ("+answers+" AND p.value = c.code)", v.LoadID, id), nil
	case concept && (f.Op == "in" || f.Op == "not-in"):
		return b.oneOf("c.code = ANY(", f), nil
	case f.Property == "inactive" && f.Op == "=" && (f.Value == "true" || f.Value == "false"):
		return "c.inactive = " + f.Value, nil
	case concept, !slices.Contains(v.Properties, f.Property):
		return "", no
	case v.URL == loinc && strings.Contains(","+strings.ToUpper(f.Value), ",LP"):
		return "", unsupported("the value set names a LOINC part by its code, which is not supported yet")
	}
	has := fmt.Sprintf("EXISTS (SELECT FROM property_l%d p WHERE p.concept = c.id AND p.code = %s", v.LoadID, b.arg(f.Property))
	switch f.Op {
	case "=":
		return has + " AND p.value = " + b.arg(f.Value) + ")", nil
	case "in":
		return has + " AND " + b.oneOf("p.value = ANY(", f) + ")", nil
	case "not-in":
		f.Op = "in"
		return "NOT " + has + " AND " + b.oneOf("p.value = ANY(", f) + ")", nil
	case "exists":
		switch f.Value {
		case "true":
			return has + ")", nil
		case "false":
			return "NOT " + has + ")", nil
		}
	}
	return "", no
}

func (b *builder) oneOf(start string, f filter) string {
	var list []string
	for v := range strings.SplitSeq(f.Value, ",") {
		list = append(list, strings.TrimSpace(v))
	}
	s := start + b.arg(list) + ")"
	if f.Op == "not-in" {
		s = "NOT " + s
	}
	return s
}

// Member answers whether a code is in a value set.
func (t *Tx) Member(url, version, system, systemVersion, code string) (Result, error) {
	if system == "" {
		return Result{}, invalid("name the code system of the code")
	}
	list, err := t.findSets(url, version)
	if err != nil {
		return Result{}, err
	}
	first, err := t.member(list[0], system, systemVersion, code)
	if err != nil || first.Yes {
		return first, err
	}
	// A "no" must not depend on which version of the value set was meant.
	for _, s := range list[1:] {
		if r, err := t.member(s, system, systemVersion, code); err != nil || r.Yes {
			var p *Problem
			if err != nil && !errors.As(err, &p) {
				return Result{}, err
			}
			return Result{}, notKnown("several versions of this value set are loaded, and they may not agree; name the version")
		}
	}
	return first, nil
}

func (t *Tx) member(s *set, system, systemVersion, code string) (Result, error) {
	b := &builder{t: t}
	sources, err := b.sources(s, system, nil)
	if err != nil {
		return Result{}, err
	}
	result := Result{Why: "the value set has no codes from this code system"}
	var doubt error
	for _, from := range sources {
		v := from.version
		if systemVersion != "" {
			want, err := t.resolve(system, systemVersion)
			if err != nil {
				return Result{}, err
			}
			if want.ID != v.ID {
				doubt = notKnown("the value set uses another version of the code system than the one that was named")
				continue
			}
		}
		c, err := t.lookup(v, from.named || systemVersion != "", code)
		var p *Problem
		if errors.As(err, &p) {
			doubt = err
			continue
		}
		if err != nil {
			return Result{}, err
		}
		if c == nil {
			if slices.ContainsFunc(from.listed, func(l string) bool { return strings.EqualFold(l, code) }) {
				doubt = notKnown("the value set lists this code, but the loaded version of the code system does not have it")
			}
			result = Result{Why: "this code does not exist in the code system", Version: v}
			continue
		}
		q := &builder{t: t}
		condition, err := q.set(s, v, nil)
		if err != nil {
			return Result{}, err
		}
		sql := fmt.Sprintf("SELECT EXISTS (SELECT FROM concept_l%d c WHERE c.id = %d AND %s)", v.LoadID, c.ID, condition)
		var yes bool
		if err := t.tx.QueryRow(t.ctx, sql, q.args...).Scan(&yes); err != nil {
			return Result{}, err
		}
		// With "not", missing facts can also make a wrong "yes".
		if q.partial {
			doubt = notKnown("the value set depends on facts about codes, and not all of this code system is loaded")
			continue
		}
		if yes {
			return Result{Yes: true, Concept: c, Version: v}, nil
		}
		why := "this code is not in the value set"
		if c.Inactive {
			why += ". It is no longer active, so the code system no longer says what it is under"
		}
		result = Result{Why: why, Version: v}
	}
	if doubt != nil {
		return Result{}, doubt
	}
	return result, nil
}

// Page is a part of an expansion.
type Page struct {
	URL, Version, Title string
	Total               int // -1 if counting took too long
	Codes               []Listed
	Versions            []Version
	// Open says that there can be codes that the publisher's files don't list.
	Open bool
}

// Listed is a code in an expansion.
type Listed struct {
	System, Version    string
	Code, Display      string
	Inactive, Abstract bool
	Names              []Name // only if asked for
	URI                string // of ICD-11

	id int32
	n  int // which source it is from
}

// Expansion says what to list.
type Expansion struct {
	URL, Version string
	// System lists all codes of a code system instead of a value set.
	System, SystemVersion string
	Offset                int
	Count                 int // -1 for all
	ActiveOnly            bool
	// Filter has the starts of words, in any order. All of them must be in one name, in any language.
	Filter    string
	Languages []string // for the display
	Names     bool
}

// MaxPage is the most codes in one answer.
const MaxPage = 1000

// Expand lists codes of a value set. Codes that only group others come last. With a filter, codes with
// the shortest matching name come first.
func (t *Tx) Expand(e Expansion) (Page, error) {
	var s *set
	if e.System != "" {
		var err error
		if s, err = whole(include{System: e.System, Version: e.SystemVersion}); err != nil {
			return Page{}, err
		}
	} else {
		list, err := t.findSets(e.URL, e.Version)
		if err != nil {
			return Page{}, err
		}
		s = list[0]
	}
	b := &builder{t: t}
	sources, err := b.sources(s, "", nil)
	if err != nil {
		return Page{}, err
	}
	typed := words.Split(e.Filter)
	if strings.TrimSpace(e.Filter) != "" && len(typed) == 0 {
		return Page{}, invalid("the filter has no letters or numbers")
	}
	page := Page{URL: s.URL, Version: s.Version, Title: s.Title, Total: -1}
	b.parts = 0
	var from []string
	quick := "" // the same as from, but only with short names
	for i, x := range sources {
		v := x.version
		if v.Content != "complete" {
			return Page{}, notKnown("not all codes of a code system that the value set uses are loaded, so they can't be listed")
		}
		condition, err := b.set(s, v, nil)
		if err != nil {
			return Page{}, err
		}
		if e.ActiveOnly {
			condition += " AND NOT c.inactive"
		}
		found, short, length := "", "", "0"
		if len(typed) > 0 {
			if !v.Searchable {
				return Page{}, notKnown("a code system that the value set uses was loaded before this server could search; load it again")
			}
			if found, short, err = b.search(v, words.Query(typed), strings.TrimSpace(e.Filter)); err != nil {
				return Page{}, err
			}
			length = "m.length"
		}
		one := func(found, condition string) string {
			return fmt.Sprintf("SELECT %d AS n, %s AS length, c.id, c.code, c.display, c.inactive, c.abstract FROM concept_l%d c%s WHERE c.version_id = %d AND NOT c.place AND %s", i, length, v.LoadID, found, v.ID, condition)
		}
		from = append(from, one(found, condition))
		if short != "" && len(sources) == 1 {
			quick = one(short, condition+" AND NOT c.inactive AND NOT c.abstract")
		}
		page.Versions = append(page.Versions, v)
		page.Open = page.Open || len(v.Unsure) > 0
	}
	if len(from) == 0 {
		page.Total = 0
		return page, nil
	}
	all := strings.Join(from, " UNION ALL ")
	limit := min(e.Count, MaxPage)
	if e.Count < 0 {
		limit = MaxPage + 1
	}
	order := "abstract, n, code"
	if len(typed) > 0 {
		order = "abstract, inactive, length, n, display, code"
	}
	read := func(from string) error {
		rows, err := t.tx.Query(t.ctx, fmt.Sprintf("SELECT n, id, code, display, inactive, abstract FROM (%s) x ORDER BY %s LIMIT %d OFFSET %d", from, order, limit, e.Offset), b.args...)
		if err != nil {
			return err
		}
		page.Codes, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Listed, error) {
			var l Listed
			err := r.Scan(&l.n, &l.id, &l.Code, &l.Display, &l.Inactive, &l.Abstract)
			l.System, l.Version = sources[l.n].version.URL, sources[l.n].version.Version
			return l, err
		})
		return err
	}
	// Longer names, inactive codes and those that only group others come later. So if short names fill
	// the page, nothing else can be on it.
	if quick != "" && limit > 0 && e.Count >= 0 {
		if err := read(quick); err != nil {
			return Page{}, err
		}
	}
	if len(page.Codes) < limit || limit == 0 {
		if err := read(all); err != nil {
			return Page{}, err
		}
	}
	if len(page.Codes) > MaxPage {
		return Page{}, &Problem{422, "too-costly", fmt.Sprintf("there are more than %d codes; ask for a part of them with count and offset", MaxPage)}
	}
	if err := t.describe(&page, sources, e); err != nil {
		return Page{}, err
	}
	if len(page.Codes) < limit && (len(page.Codes) > 0 || e.Offset == 0) {
		page.Total = e.Offset + len(page.Codes)
		return page, nil
	}
	// The number is useful but not needed, so it may not use up the time for the answer.
	err = pgx.BeginFunc(t.ctx, t.tx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.ctx, "SET LOCAL statement_timeout = '700ms'"); err != nil {
			return err
		}
		return tx.QueryRow(t.ctx, "SELECT count(*)::int FROM ("+all+") x", b.args...).Scan(&page.Total)
	})
	if TooSlow(err) && t.ctx.Err() == nil {
		page.Total, err = -1, nil
	}
	return page, err
}

// Common is from how many names on a word counts as common.
var Common = 200_000

// Part is how much of the names is read, in percent, to guess how long the shortest ones are.
var Part = 1

// search returns the join that finds names. Its m.length is the length of the shortest name that matches.
// For a common word, there is a second join that looks only at short names.
func (b *builder) search(v Version, query, typed string) (all, short string, err error) {
	var common bool
	err = b.t.tx.QueryRow(b.t.ctx, fmt.Sprintf("SELECT count(*) >= $2 FROM (SELECT FROM search_l%d WHERE words @@ $1::text::tsquery LIMIT $2) x", v.LoadID), query, Common).Scan(&common)
	if err != nil {
		return "", "", err
	}
	q, code := b.arg(query)+"::text::tsquery", b.arg(typed)+"::text" // someone can also type a code
	names := func(only string) string {
		return fmt.Sprintf(` JOIN (SELECT concept, min(length) AS length FROM (
		SELECT concept, length FROM search_l%[1]d WHERE words @@ %[3]s%[5]s
		UNION ALL SELECT id, 0 FROM concept_l%[1]d WHERE version_id = %[2]d AND code = %[4]s) y GROUP BY concept) m ON m.concept = c.id`, v.LoadID, v.ID, q, code, only)
	}
	if common {
		// Look at the names of each code of the value set. Collecting all names with a common word first
		// takes seconds, even if the value set is small. OFFSET 0 keeps PostgreSQL from doing it twice.
		all = fmt.Sprintf(` JOIN LATERAL (SELECT CASE WHEN c.code = %[3]s THEN 0 ELSE (SELECT min(s.length) FROM search_l%[1]d s
			WHERE s.concept = c.id AND s.words @@ %[2]s) END AS length OFFSET 0) m ON m.length IS NOT NULL`, v.LoadID, q, code)
		// How long the shortest names are, from a part of the table. A bad guess only costs time.
		var length *int32
		if err := b.t.tx.QueryRow(b.t.ctx, fmt.Sprintf("SELECT percentile_disc(0.02) WITHIN GROUP (ORDER BY length) FROM search_l%d TABLESAMPLE SYSTEM (%d)", v.LoadID, Part)).Scan(&length); err != nil {
			return "", "", err
		}
		if length != nil {
			short = names(fmt.Sprintf(" AND length <= %d", *length))
		}
		return all, short, nil
	}
	return names(""), "", nil
}

// describe adds what the codes of a page are called, and their URIs.
func (t *Tx) describe(page *Page, sources []*origin, e Expansion) error {
	for n, from := range sources {
		var ids []int32
		for _, l := range page.Codes {
			if l.n == n {
				ids = append(ids, l.id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		uris, err := t.addURIs(from.version, ids)
		if err != nil {
			return err
		}
		names := map[int32][]Name{}
		if e.Names || len(e.Languages) > 0 {
			if names, err = t.names(from.version.LoadID, ids); err != nil {
				return err
			}
		}
		for i := range page.Codes {
			l := &page.Codes[i]
			if l.n != n {
				continue
			}
			l.URI = uris[l.id]
			l.Display = display(from.version, l.Display, names[l.id], e.Languages)
			if e.Names {
				l.Names = names[l.id]
			}
		}
	}
	return nil
}
