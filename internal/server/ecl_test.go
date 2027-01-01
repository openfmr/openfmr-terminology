package server

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/ecl"
	"github.com/openfmr/openfmr-terminology/internal/sample"
)

type fact struct {
	Source, Type, Target int // Target is -1 for a value
	Value                string
	Group                int
}

type aName struct {
	Concept               int
	Language, Kind, Value string
	Preferred, Acceptable []string
}

// slow works out expressions in the simplest way: one concept after the other, without any index.
type slow struct {
	n       int
	id      map[string]int
	parent  [][2]int // child, parent
	member  [][2]int // refset, concept
	facts   []fact
	reaches [][]bool // from, up to
	known   map[string][]bool
	props   map[int]map[string]string // and active
	names   []aName
	old     []struct{ Old, Set, New int }
}

func (s *slow) climb() {
	up := make([][]int, s.n)
	for _, p := range s.parent {
		up[p[0]] = append(up[p[0]], p[1])
	}
	s.reaches = make([][]bool, s.n)
	for i := range s.n {
		seen := make([]bool, s.n)
		todo := slices.Clone(up[i])
		for len(todo) > 0 {
			x := todo[0]
			todo = todo[1:]
			if !seen[x] {
				seen[x] = true
				todo = append(todo, up[x]...)
			}
		}
		s.reaches[i] = seen
	}
}

// set remembers what it worked out, because true asks for the same sets for each concept.
func (s *slow) set(e ecl.Expr) []bool {
	key := fmt.Sprintf("%#v", e)
	if _, ok := s.known[key]; !ok {
		s.known[key] = s.workOut(e)
	}
	return s.known[key]
}

func (s *slow) workOut(e ecl.Expr) []bool {
	out := make([]bool, s.n)
	switch e := e.(type) {
	case ecl.Any:
		for i := range out {
			out[i] = true
		}
	case ecl.Concept:
		out[s.id[e.ID]] = true
	case ecl.Members:
		of := s.set(e.Of)
		for _, m := range s.member {
			out[m[1]] = out[m[1]] || of[m[0]]
		}
	case ecl.Compound:
		copy(out, s.set(e.Parts[0]))
		for _, p := range e.Parts[1:] {
			for i, in := range s.set(p) {
				switch e.Op {
				case "AND":
					out[i] = out[i] && in
				case "OR":
					out[i] = out[i] || in
				case "MINUS":
					out[i] = out[i] && !in
				}
			}
		}
	case ecl.Walk:
		of := s.set(e.Of)
		near := map[[2]int]bool{}
		for _, p := range s.parent {
			near[p] = true
		}
		for i := range out {
			for j := range out {
				low, high := i, j
				if e.Op[0] == '>' {
					low, high = j, i
				}
				step := s.reaches[low][high]
				if strings.HasSuffix(e.Op, "!") {
					step = near[[2]int{low, high}]
				}
				if of[j] && (i != j && step || i == j && len(strings.TrimSuffix(e.Op, "!")) == 2) {
					out[i] = true
				}
			}
		}
	case ecl.Refined:
		copy(out, s.set(e.Of))
		for i := range out {
			if !out[i] {
				continue
			}
			var mine []fact
			for _, f := range s.facts {
				if f.Source == i {
					mine = append(mine, f)
				}
			}
			out[i] = s.true(e.By, i, mine)
		}
	case ecl.Edge:
		of := s.set(e.Of)
		for i := range out {
			out[i] = of[i]
			for j := range out {
				low, high := i, j
				if e.Op == "!!<" {
					low, high = j, i
				}
				if i != j && of[j] && s.reaches[low][high] {
					out[i] = false
				}
			}
		}
	case ecl.Dotted:
		of, name := s.set(e.Of), s.set(e.Name)
		for _, f := range s.facts {
			if f.Target >= 0 && of[f.Source] && name[f.Type] {
				out[f.Target] = true
			}
		}
	case ecl.History:
		of := s.set(e.Of)
		copy(out, of)
		for _, o := range s.old {
			in := e.Profile == "MAX" || o.Set == s.id[sample.SameAs] || e.Profile == "MOD" && o.Set == s.id[sample.WasA]
			if e.Sets != nil {
				in = s.set(e.Sets)[o.Set]
			}
			out[o.Old] = out[o.Old] || in && of[o.New]
		}
	case ecl.Filtered:
		copy(out, s.set(e.Of))
		for i := range out {
			if !out[i] {
				continue
			}
			if !e.Names {
				out[i] = !slices.ContainsFunc(e.By, func(f ecl.Filter) bool { return s.concept(f, i) != (f.Op != "!=") })
				continue
			}
			out[i] = slices.ContainsFunc(s.names, func(n aName) bool {
				return n.Concept == i && !slices.ContainsFunc(e.By, func(f ecl.Filter) bool { return s.name(f, n) != (f.Op != "!=") })
			})
		}
	}
	return out
}

// concept and name work out a filter as if it had =, or what else it has instead of !=.
func (s *slow) concept(f ecl.Filter, i int) bool {
	have := s.props[i][f.Field]
	switch f.Field {
	case "moduleId":
		return s.set(f.Of)[s.id[have]]
	case "effectiveTime":
		return slices.ContainsFunc(f.Words, func(w string) bool { return compares(strings.Compare(have, w), strings.Replace(f.Op, "!=", "=", 1)) })
	}
	return slices.Contains(f.Words, have)
}

func (s *slow) name(f ecl.Filter, n aName) bool {
	switch f.Field {
	case "language":
		return slices.Contains(f.Words, n.Language)
	case "type":
		return slices.Contains(f.Words, map[string]string{"900000000000003001": "fsn", "900000000000013009": "syn"}[n.Kind])
	case "dialectId":
		return slices.ContainsFunc(f.Dialects, func(d ecl.Dialect) bool {
			return d.Use != "acceptable" && slices.Contains(n.Preferred, d.ID) || d.Use != "preferred" && slices.Contains(n.Acceptable, d.ID)
		})
	case "term":
		return slices.ContainsFunc(f.Terms, func(t ecl.Term) bool {
			if t.Kind == "wild" { // the test has only *x*
				return strings.Contains(strings.ToLower(n.Value), strings.ToLower(strings.Trim(t.Text, "*")))
			}
			have := strings.FieldsFunc(strings.ToLower(n.Value), func(r rune) bool { return strings.ContainsRune(" -()", r) })
			return !slices.ContainsFunc(strings.Fields(strings.ToLower(t.Text)), func(w string) bool {
				return !slices.ContainsFunc(have, func(h string) bool { return strings.HasPrefix(h, w) })
			})
		})
	}
	panic(f.Field)
}

func compares(c int, op string) bool {
	switch op {
	case "=":
		return c == 0
	case "!=":
		return c != 0
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	}
	return c >= 0
}

// fits returns the relationships of the concept i, or of one group, that r asks for.
func (s *slow) fits(r ecl.Refinement, i int, facts []fact) (n int) {
	switch r := r.(type) {
	case ecl.Attribute:
		for _, f := range facts {
			if f.Target >= 0 && s.set(r.Name)[f.Type] && s.set(r.Value)[f.Target] != r.Not {
				n++
			}
		}
	case ecl.Back:
		for _, f := range s.facts {
			if f.Target == i && s.set(r.Name)[f.Type] && s.set(r.Value)[f.Source] != r.Not {
				n++
			}
		}
	case ecl.Compare:
		for _, f := range facts {
			if f.Value == "" || !s.set(r.Name)[f.Type] {
				continue
			}
			ok := false
			switch number, is := strings.CutPrefix(f.Value, "#"); {
			case r.Number != "":
				have, _ := strconv.ParseFloat(number, 64)
				want, _ := strconv.ParseFloat(r.Number, 64)
				ok = is && compares(cmp.Compare(have, want), r.Op)
			case r.Bool != "":
				ok = (f.Value == "true" || f.Value == "false") && (f.Value == r.Bool) == (r.Op == "=")
			default:
				in := slices.ContainsFunc(r.Texts, func(t ecl.Term) bool {
					if t.Kind == "wild" {
						return strings.Contains(f.Value, strings.Trim(t.Text, "*"))
					}
					return f.Value == `"`+t.Text+`"`
				})
				ok = f.Value[0] == '"' && in == (r.Op == "=")
			}
			if ok {
				n++
			}
		}
	case ecl.Group:
		groups := map[int][]fact{}
		for i, f := range facts {
			if f.Group == 0 {
				if s.asks(r.Of, i, f) {
					groups[-1-i] = []fact{f}
				}
			} else {
				groups[f.Group] = append(groups[f.Group], f)
			}
		}
		for _, g := range groups {
			if s.true(r.Of, i, g) {
				n++
			}
		}
	}
	return n
}

// asks reports whether r names something that f is.
func (s *slow) asks(r ecl.Refinement, i int, f fact) bool {
	switch r := r.(type) {
	case ecl.Count:
		return s.asks(r.Of, i, f)
	case ecl.Several:
		return slices.ContainsFunc(r.Parts, func(p ecl.Refinement) bool { return s.asks(p, i, f) })
	}
	return s.fits(r, i, []fact{f}) > 0
}

func (s *slow) true(r ecl.Refinement, i int, facts []fact) bool {
	switch r := r.(type) {
	case ecl.Count:
		n := s.fits(r.Of, i, facts)
		return n >= r.Min && (r.Max < 0 || n <= r.Max)
	case ecl.Several:
		for _, p := range r.Parts {
			if s.true(p, i, facts) != (r.Op == "AND") {
				return r.Op == "OR"
			}
		}
		return r.Op == "AND"
	}
	return s.fits(r, i, facts) > 0
}

// random makes expressions. Most concepts are near the root, so that the sets are not all empty.
type random struct {
	*rand.Rand
	codes, sets, types []string
}

func (r random) one(list []string) string { return list[r.IntN(len(list))] }

func (r random) expr(depth int) string {
	c := r.codes[r.IntN(1+r.IntN(len(r.codes)))]
	if depth <= 0 {
		return []string{"<< ", "<", "", "<!", ">>"}[r.IntN(5)] + c
	}
	in := func() string { return "(" + r.expr(depth-1) + ")" }
	switch r.IntN(17) {
	case 0:
		return "*"
	case 12:
		return r.one([]string{"!!> ", "!!< "}) + r.one([]string{"*", in(), in(), in()})
	case 13:
		return in() + " . " + r.one([]string{"*", r.types[0], r.types[1], "<<" + r.types[2]})
	case 14:
		return in() + r.one([]string{"{{ + HISTORY }}", "{{+HISTORY-MIN}}", "{{ +HISTORY-MOD }}", "{{ + HISTORY (" + sample.WasA + ") }}", "{{ + HISTORY-MAX }}"})
	case 15, 16:
		return in() + strings.Repeat(r.filter(), 1+r.IntN(2))
	case 1, 2:
		return []string{"<", "<<", "<!", "<<!", ">", ">>", ">!", ">>!"}[r.IntN(8)] + in()
	case 3:
		return []string{"<", "<<", "<!", "<<!", ">", ">>", ">!", ">>!"}[r.IntN(8)] + r.one([]string{"*", c, "^" + r.one(r.sets)})
	case 4:
		return "^ (" + strings.Join(r.sets[:1+r.IntN(len(r.sets))], " OR ") + ")"
	case 5, 6, 7:
		op := r.one([]string{" AND ", " OR ", " , "})
		return in() + op + in() + strings.Repeat(op+in(), r.IntN(2))
	case 8:
		return in() + " MINUS " + in()
	default:
		return r.one([]string{"*", in(), "<< " + c}) + ": " + r.refinement(depth, false)
	}
}

func (r random) filter() string {
	var list []string
	names := r.IntN(2) == 0
	for range 1 + r.IntN(2) {
		if names {
			list = append(list, r.one([]string{"term", "language", "type", "dialectId", "term"}))
		} else {
			list = append(list, r.one([]string{"active", "definitionStatus", "moduleId", "effectiveTime"}))
		}
	}
	for i, field := range list {
		value, op := "", r.one([]string{" = ", " = ", " != "})
		switch field {
		case "term":
			value = r.one([]string{`"made amb"`, `"1"`, `("finding 1" "root")`, `wild:"*MBER*"`, `(wild:"*up a*" match:"hallazgo")`, `"up 7 made"`})
		case "language":
			value = r.one([]string{"en", "es", "(en es)"})
		case "type":
			value = r.one([]string{"syn", "fsn", "(syn fsn)"})
		case "dialectId":
			value = r.one([]string{"900000000000508004", "900000000000508004 (accept)", "(900000000000509007 (prefer) 900000000000508004) (accept)"})
		case "active":
			value = r.one([]string{"true", "false", "1", "0"})
		case "definitionStatus":
			value = r.one([]string{"primitive", "defined", "(primitive defined)"})
		case "moduleId":
			value = r.one([]string{"900000000000207008", "<< " + r.codes[3], "(900000000000207008 " + r.codes[7] + ")"})
		case "effectiveTime":
			value = `"20250601"`
			op = r.one([]string{" = ", " != ", " < ", " <= ", " > ", " >= "})
		}
		list[i] = field + op + value
	}
	return " {{ " + map[bool]string{true: r.one([]string{"D ", ""}), false: "C "}[names] + strings.Join(list, ", ") + " }}"
}

func (r random) refinement(depth int, inGroup bool) string {
	often := func() string {
		return r.one([]string{"", "", "", "", "[0..0] ", "[0..1] ", "[1..1] ", "[1..*] ", "[2..3] ", "[0..*] ", "[2..*] "})
	}
	part := func() string {
		switch x := r.IntN(6); {
		case x < 2 && !inGroup:
			return often() + "{" + r.refinement(depth-1, true) + "}"
		case x == 2 && depth > 0:
			return "(" + r.refinement(depth-1, inGroup) + ")"
		}
		name := r.one([]string{"*", r.one(r.types), r.one(r.types), "(" + r.types[0] + " OR " + r.types[1] + ")", "<<" + r.types[2]})
		switch x := r.IntN(8); {
		case x == 0:
			return often() + name + r.one([]string{" = ", " != ", " < ", " <= ", " > ", " >= "}) + r.one([]string{"#5", "#5.50", "#-1", "#40"})
		case x == 1:
			return often() + name + r.one([]string{" = ", " != "}) + r.one([]string{"true", "false", `"made up"`, `("made up" "other")`, `wild:"*up*"`})
		case x == 2 && !inGroup:
			name = "R " + name
		}
		return often() + name + r.one([]string{" = ", " = ", " != "}) + r.one([]string{"*", "(" + r.expr(depth-2) + ")", "<<" + r.one(r.codes[:12])})
	}
	s := part()
	if n := r.IntN(3); n > 0 {
		op := r.one([]string{" AND ", " OR ", ", "})
		s += strings.Repeat(op+part(), 1) + strings.Repeat(op+part(), n-1)
	}
	return s
}

func TestECL(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	load := w.snomed(sample.SNOMED{Concepts: 150, Date: "20260101", Circle: true, Maps: true}).Load
	s := &slow{id: map[string]int{}, known: map[string][]bool{}}
	rows, err := w.db.Query(t.Context(), "SELECT code, id FROM concept WHERE load_id = $1 ORDER BY id", load)
	if err != nil {
		t.Fatal(err)
	}
	code, id := "", 0
	names := map[int]string{}
	if _, err := pgx.ForEachRow(rows, []any{&code, &id}, func() error { s.id[code], names[id] = id, code; s.n = max(s.n, id+1); return nil }); err != nil {
		t.Fatal(err)
	}
	r := random{Rand: rand.New(rand.NewPCG(8, 9))}
	n := func(i int) int { return s.id[sample.ID(i, "10")] }
	for i := range 150 {
		r.codes = append(r.codes, sample.ID(i, "10"))
	}
	r.types = []string{"363698007", r.codes[140], r.codes[4]}
	r.sets = []string{r.codes[0], r.codes[5], r.codes[60]}
	// More relationships and members than the sample has: several types and groups, and numbers.
	batch := &pgx.Batch{}
	for range 500 {
		kind := s.id[r.types[r.IntN(2)]]
		if r.IntN(3) == 0 {
			kind = n(4 + r.IntN(30))
		}
		if r.IntN(10) == 0 {
			batch.Queue("INSERT INTO relation VALUES ($1, $2, $3, NULL, $4, $5)", load, n(r.IntN(150)), kind, r.one([]string{"#5", "#5.5", "#-1.0", "#40", `"made up"`, `"other"`, "true", "false"}), r.IntN(3))
			continue
		}
		batch.Queue("INSERT INTO relation VALUES ($1, $2, $3, $4, NULL, $5)", load, n(r.IntN(150)), kind, n(r.IntN(60)), r.IntN(3))
	}
	for range 60 {
		batch.Queue("INSERT INTO member VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", load, s.id[r.sets[1+r.IntN(2)]], n(r.IntN(150)))
	}
	// The sample has the same date, module and status for each concept.
	for i := range 150 {
		change := func(name, value string) {
			batch.Queue("UPDATE property SET value = $4 WHERE load_id = $1 AND concept = $2 AND code = $3", load, n(i), name, value)
		}
		change("effectiveTime", r.one([]string{"20250531", "20250601", "20251231"}))
		change("moduleId", r.one([]string{"900000000000207008", r.codes[7], r.codes[20]}))
		change("sufficientlyDefined", r.one([]string{"true", "false"}))
	}
	for range 60 {
		batch.Queue("INSERT INTO property (load_id, concept, code, kind, value) VALUES ($1, $2, $3, 'code', $4)", load, n(r.IntN(150)), r.one([]string{sample.SameAs, sample.WasA}), r.one(r.codes))
	}
	if err := w.db.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatal(err)
	}
	pairs := func(sql string) [][2]int {
		rows, err := w.db.Query(t.Context(), sql, load)
		if err != nil {
			t.Fatal(err)
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (p [2]int, err error) { err = r.Scan(&p[0], &p[1]); return })
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	s.parent, s.member = pairs("SELECT child, parent FROM parent WHERE load_id = $1"), pairs("SELECT refset, concept FROM member WHERE load_id = $1")
	rows, err = w.db.Query(t.Context(), "SELECT source, type, coalesce(target, -1), coalesce(value, ''), grp FROM relation WHERE load_id = $1", load)
	if err != nil {
		t.Fatal(err)
	}
	if s.facts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[fact]); err != nil {
		t.Fatal(err)
	}
	rows, err = w.db.Query(t.Context(), "SELECT concept, language, kind, value, preferred, acceptable FROM name WHERE load_id = $1", load)
	if err != nil {
		t.Fatal(err)
	}
	if s.names, err = pgx.CollectRows(rows, pgx.RowToStructByPos[aName]); err != nil {
		t.Fatal(err)
	}
	s.props = map[int]map[string]string{}
	rows, err = w.db.Query(t.Context(), "SELECT concept, code, value FROM property WHERE load_id = $1 UNION ALL SELECT id, 'active', CASE WHEN inactive THEN 'false' ELSE 'true' END FROM concept WHERE load_id = $1", load)
	if err != nil {
		t.Fatal(err)
	}
	prop, value := "", ""
	if _, err := pgx.ForEachRow(rows, []any{&id, &prop, &value}, func() error {
		if s.props[id] == nil {
			s.props[id] = map[string]string{}
		}
		switch prop {
		case "sufficientlyDefined":
			prop, value = "definitionStatus", map[string]string{"true": "defined", "false": "primitive"}[value]
		case sample.SameAs, sample.WasA:
			s.old = append(s.old, struct{ Old, Set, New int }{id, s.id[prop], s.id[value]})
		}
		s.props[id][prop] = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.climb()

	some, grouped := 0, 0
	for i := range 1200 {
		text := r.expr(1 + r.IntN(3))
		if i%4 == 0 { // the hardest part gets more
			pair := func() string {
				return r.one([]string{"", "", "", "[0..0] ", "[1..1] ", "[2..*] "}) + r.one([]string{"*", r.types[0], r.types[1]}) + r.one([]string{" = ", " != "}) + "<<" + r.one(r.codes[:12])
			}
			text = "*: " + r.one([]string{"", "", "[0..0] ", "[2..2] "}) + "{" + pair() + r.one([]string{", ", " OR "}) + pair() + "}"
		}
		e, err := ecl.Parse(text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		var want, out []string
		for id, in := range s.set(e) {
			if in {
				want = append(want, names[id])
			} else {
				out = append(out, names[id])
			}
		}
		slices.Sort(want)
		address := sct + "?fhir_vs=ecl/" + url.PathEscape(text)
		status, o := w.get("ValueSet/$expand", "url", address, "count", "1000")
		got := codes(o)
		slices.Sort(got)
		if status != 200 || !slices.Equal(got, want) {
			t.Errorf("%s: %d, %d codes, not %d: %.200v", text, status, len(got), len(want), o["issue"])
			continue
		}
		// The other question must have the same answer.
		if len(want) > 0 {
			w.want("yes", "ValueSet/$validate-code", "url", address, "system", sct, "code", want[i%len(want)])
		}
		if len(out) > 0 {
			w.want("no", "ValueSet/$validate-code", "url", address, "system", sct, "code", out[i%len(out)])
		}
		if len(want) > 0 && len(out) > 0 {
			some++
			if strings.Contains(text, "{") {
				grouped++
			}
		}
	}
	if some < 500 || grouped < 300 {
		t.Errorf("only %d expressions, %d with groups, had some codes but not all", some, grouped)
	}

	root := "138875005"
	w.sets(`"url":"http://example.org/ecl","compose":{"include":[{"system":"`+sct+`","filter":[{"property":"constraint","op":"=","value":"<! `+root+` |Made-up root|"}]}]}`,
		`"url":"http://example.org/bad","compose":{"include":[{"system":"`+sct+`","filter":[{"property":"constraint","op":"=","value":"<! `+root+` AND"}]}]}`,
		`"url":"http://example.org/other","compose":{"include":[{"system":"http://example.org/colours","filter":[{"property":"constraint","op":"=","value":"*"}]}]}`)
	for _, x := range [][2]string{
		{"yes", "http://example.org/ecl"}, {"422 invalid", "http://example.org/bad"},
		{"yes", sct + "?fhir_vs=ecl/<! " + root + " |Made-up root|"}, // not encoded
		{"yes", first + "?fhir_vs=ecl/" + url.PathEscape("<! "+root+" |100% made up|")},
		{"400 invalid", sct + "?fhir_vs=ecl/"}, {"400 invalid", sct + "?fhir_vs=ecl/" + root + " AND"},
		{"422 not-supported", sct + "?fhir_vs=ecl/*: {R * = *}"},
		{"422 not-supported", sct + "?fhir_vs=ecl/* {{ D active = false }}"},
		{"422 not-supported", sct + `?fhir_vs=ecl/*: * = wild:"*é"`},
		{"422 not-supported", sct + `?fhir_vs=ecl/* {{ term = "-" }}`},
		{"422 incomplete", sct + "?fhir_vs=ecl/* {{ dialectId = " + root + " }}"}, // no names
		{"422 not-supported", sct + "?fhir_vs=ecl/*: 116680003 = " + root},
		{"422 incomplete", sct + "?fhir_vs=ecl/<< " + sample.ID(5000, "10")}, // not in this release
		{"422 incomplete", sct + "?fhir_vs=ecl/^ " + sample.ID(9, "10")},     // no members
		{"422 incomplete", sct + "?fhir_vs=ecl/^ (" + r.sets[0] + " OR " + sample.ID(149, "10") + " OR " + sample.ID(148, "10") + ")"},
	} {
		w.want(x[0], "ValueSet/$validate-code", "url", x[1], "system", sct, "code", sample.ID(0, "10"))
	}
	if logs := w.logs.String(); strings.Contains(logs, "ecl") || strings.Contains(logs, root) {
		t.Error("an expression is in the logs")
	}
}

// The random expressions are about relationships that the test wrote. These are about what the loader reads.
func TestECLFromFiles(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	load := w.snomed(sample.SNOMED{Concepts: 120, Date: "20260101", Maps: true}).Load
	c := func(i int) string { return sample.ID(i, "10") }
	ask := func(text string) (int, map[string]any) {
		return w.get("ValueSet/$expand", "url", sct+"?fhir_vs=ecl/"+url.PathEscape(text), "count", "1000")
	}
	check := func(text string, want ...string) {
		t.Helper()
		status, o := ask(text)
		got := codes(o)
		slices.Sort(got)
		slices.Sort(want)
		if status != 200 || !slices.Equal(got, want) {
			t.Errorf("%s: %d %v, not %v", text, status, got, want)
		}
	}
	// 49 is an old concept. 48 is the same, and 20 is what it was.
	check(c(48)+" {{ + HISTORY-MIN }}", c(48), c(49))
	check(c(20)+" {{ + HISTORY-MIN }}", c(20))
	check(c(20)+" {{ + HISTORY-MOD }}", c(20), c(49))
	check(c(20)+" {{ + HISTORY }}", c(20), c(49))
	check(c(20)+" {{ + HISTORY ("+sample.SameAs+") }}", c(20))
	check("("+c(48)+" OR "+c(49)+" OR "+c(50)+") {{ C active = false }}", c(49))
	check("("+c(48)+" OR "+c(49)+") {{ C effectiveTime = \"20260101\" }}", c(48), c(49))
	check("(" + c(48) + " OR " + c(49) + ") {{ C effectiveTime > \"20260101\" }}")
	check("* {{ C definitionStatus = defined }}")
	check("("+c(0)+" OR "+c(100)+"): [1..1] 363698007 >= #5.50", c(100))
	check("*: 363698007 > #5.50")
	// Accents and capital letters don't matter for words, and for * only accents do.
	check("* {{ term = \"NUMERO hallaz 9\" }}", c(9), c(93), c(96), c(99), c(90))
	check("* {{ term = wild:\"*NÚMERO 9\" }}", c(9))
	check("* {{ term = wild:\"*numero 9\" }}")
	check("* {{ term = \"hallaz 9\", language = en }}")
	check("* {{ term = \"made\" }} {{ term = \"hallaz 9\" }}", c(9), c(93), c(96), c(99), c(90))
	check("* {{ term = \"made hallaz\" }}") // not in one name

	// A definition can have more words than are kept for searching.
	long := "first"
	for i := range 300 {
		long += fmt.Sprintf(" w%d", i)
	}
	if _, err := w.db.Exec(t.Context(), `INSERT INTO name (load_id, concept, language, kind, value)
		SELECT load_id, id, 'en', '900000000000550004', $3 FROM concept WHERE load_id = $1 AND code = $2`, load, c(7), long+" lastword"); err != nil {
		t.Fatal(err)
	}
	check("* {{ term = \"lastword\" }}", c(7))
	check("* {{ term = \"lastword\", type = (syn fsn) }}")
	check("* {{ term = \"lastword\", type = def }}", c(7))

	// A release that was loaded before the dates and the history were kept.
	if _, err := w.db.Exec(t.Context(), "UPDATE version SET properties = array_remove(properties, 'effectiveTime') WHERE load_id = $1", load); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"* {{ + HISTORY }}", "* {{ C effectiveTime > \"20200101\" }}"} {
		if status, o := ask(text); status != 422 || !strings.Contains(fmt.Sprint(o), "load it again") {
			t.Errorf("%s: %d %v", text, status, o)
		}
	}
	// Each ^ inside another looks whether the reference sets have members, but only once. The only member
	// of this one is itself.
	if _, err := w.db.Exec(t.Context(), "INSERT INTO member SELECT load_id, id, id FROM concept WHERE load_id = $1 AND code = $2", load, c(5)); err != nil {
		t.Fatal(err)
	}
	deep := func(sign string, n int) string { return strings.Repeat(sign+"(", n) + c(5) + strings.Repeat(")", n) }
	check(deep("^", 16), c(5))
	check(deep("!!>", 3), c(5))
	if status, o := ask(deep("!!>", 16)); status != 422 || !strings.Contains(fmt.Sprint(o), "too large") {
		t.Errorf("a very expensive expression: %d %v", status, o)
	}
}
