package server

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/ecl"
	"github.com/openfmr/openfmr-terminology/internal/sample"
)

type fact struct{ Source, Type, Target, Group int } // Target is -1 for a number

// slow works out expressions in the simplest way: one concept after the other, without any index.
type slow struct {
	n       int
	id      map[string]int
	parent  [][2]int // child, parent
	member  [][2]int // refset, concept
	facts   []fact
	reaches [][]bool // from, up to
	known   map[string][]bool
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
			out[i] = s.true(e.By, mine)
		}
	}
	return out
}

func (s *slow) true(r ecl.Refinement, facts []fact) bool {
	switch r := r.(type) {
	case ecl.Attribute:
		name, value := s.set(r.Name), s.set(r.Value)
		return slices.ContainsFunc(facts, func(f fact) bool { return f.Target >= 0 && name[f.Type] && value[f.Target] != r.Not })
	case ecl.Several:
		for _, p := range r.Parts {
			if s.true(p, facts) != (r.Op == "AND") {
				return r.Op == "OR"
			}
		}
		return r.Op == "AND"
	case ecl.Group:
		groups := map[int][]fact{}
		for i, f := range facts {
			if f.Group == 0 {
				groups[-1-i] = []fact{f}
			} else {
				groups[f.Group] = append(groups[f.Group], f)
			}
		}
		for _, g := range groups {
			if s.true(r.Of, g) {
				return true
			}
		}
	}
	return false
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
	switch r.IntN(12) {
	case 0:
		return "*"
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

func (r random) refinement(depth int, inGroup bool) string {
	part := func() string {
		switch x := r.IntN(6); {
		case x < 2 && !inGroup:
			return "{" + r.refinement(depth-1, true) + "}"
		case x == 2 && depth > 0:
			return "(" + r.refinement(depth-1, inGroup) + ")"
		}
		name := r.one([]string{"*", r.one(r.types), r.one(r.types), "(" + r.types[0] + " OR " + r.types[1] + ")", "<<" + r.types[2]})
		return name + r.one([]string{" = ", " = ", " != "}) + r.one([]string{"*", "(" + r.expr(depth-2) + ")", "<<" + r.one(r.codes[:12])})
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
	load := w.snomed(sample.SNOMED{Concepts: 150, Date: "20260101", Circle: true}).Load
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
			batch.Queue("INSERT INTO relation VALUES ($1, $2, $3, NULL, '#5', $4)", load, n(r.IntN(150)), kind, r.IntN(3))
			continue
		}
		batch.Queue("INSERT INTO relation VALUES ($1, $2, $3, $4, NULL, $5)", load, n(r.IntN(150)), kind, n(r.IntN(60)), r.IntN(3))
	}
	for range 60 {
		batch.Queue("INSERT INTO member VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", load, s.id[r.sets[1+r.IntN(2)]], n(r.IntN(150)))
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
	rows, err = w.db.Query(t.Context(), "SELECT source, type, coalesce(target, -1), grp FROM relation WHERE load_id = $1", load)
	if err != nil {
		t.Fatal(err)
	}
	if s.facts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[fact]); err != nil {
		t.Fatal(err)
	}
	s.climb()

	some, grouped := 0, 0
	for i := range 600 {
		text := r.expr(1 + r.IntN(3))
		if i%4 == 0 { // the hardest part gets more
			pair := func() string {
				return r.one([]string{"*", r.types[0], r.types[1]}) + r.one([]string{" = ", " != "}) + "<<" + r.one(r.codes[:12])
			}
			text = "*: {" + pair() + r.one([]string{", ", " OR "}) + pair() + "}"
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
	if some < 250 || grouped < 150 {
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
		{"422 not-supported", sct + "?fhir_vs=ecl/*: [0..1] * = *"},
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
