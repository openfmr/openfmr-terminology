package server

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/expression"
	"github.com/openfmr/openfmr-terminology/internal/sample"
)

// The sample's rules: Site is for what is under 4, in groups, once in each. Side is for what is under 1,
// once, never in a group, and leads to what is under 3. Strength is for the members of 0, and above 0.
func TestMade(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	load := w.snomed(sample.SNOMED{Concepts: 120, Date: "20260101", Maps: true, Rules: true}).Load
	c := func(i int) string { return sample.ID(i, "10") }
	fill := strings.NewReplacer("SITE", sample.Site, "SIDE", sample.Side, "STRENGTH", sample.Strength)
	// 0 to 19 are right under the root, and these are under 4, 1 and 3.
	change := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.db.Exec(t.Context(), sql, append([]any{load}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	link := func(child, parent string) {
		change(`INSERT INTO parent SELECT $1, c.id, p.id FROM concept c, concept p WHERE c.load_id = $1 AND p.load_id = $1 AND c.code = $2 AND p.code = $3 ON CONFLICT DO NOTHING`, child, parent)
		change(`INSERT INTO above SELECT $1, a.ancestor, c.id FROM above a, concept c, concept p WHERE a.load_id = $1 AND c.load_id = $1 AND p.load_id = $1 AND c.code = $2 AND p.code = $3 AND a.concept = p.id ON CONFLICT DO NOTHING`, child, parent)
	}
	change(`DELETE FROM relation WHERE load_id = $1`)
	change(`DELETE FROM parent p USING concept c WHERE p.load_id = $1 AND c.load_id = $1 AND c.id = p.child AND c.code = ANY($2)`, []string{c(20), c(21), c(22), c(23), c(24)})
	change(`DELETE FROM above a USING concept c WHERE a.load_id = $1 AND c.load_id = $1 AND c.id = a.concept AND a.ancestor <> a.concept AND c.code = ANY($2)`, []string{c(20), c(21), c(22), c(23), c(24)})
	link(c(20), c(4))
	link(c(21), c(1))
	link(c(22), c(3))
	link(c(23), c(22))
	link(c(24), c(20))
	say := func(from, kind, to, value string, group int) {
		change(`INSERT INTO relation SELECT $1, f.id, k.id, (SELECT id FROM concept WHERE load_id = $1 AND code = $4), nullif($5, ''), $6 FROM concept f, concept k WHERE f.load_id = $1 AND k.load_id = $1 AND f.code = $2 AND k.code = $3`, from, kind, to, value, group)
	}
	// 24 is defined as a 20 with the site 22 and the strength 5.
	say(c(24), sample.Site, c(22), "", 1)
	say(c(24), sample.Strength, "", "#5", 1)
	change(`UPDATE property SET value = 'true' FROM concept c WHERE property.load_id = $1 AND c.load_id = $1 AND c.id = concept AND c.code = $2 AND property.code = 'sufficientlyDefined'`, c(24))

	const validate = "CodeSystem/$validate-code"
	for _, x := range [][2]string{
		{"yes", c(20) + ":{SITE=" + c(23) + "}"}, {"yes", c(20) + ":SITE=" + c(23)}, {"yes", c(20) + " |a| : { SITE |b| = " + c(23) + " |c| }"},
		{"yes", c(20) + "+" + c(21)}, {"yes", c(20) + "+" + c(21) + ":SIDE=" + c(22) + ",{SITE=" + c(5) + "}"}, {"yes", c(21) + ":SIDE=" + c(22)},
		{"yes", c(20) + ":{SITE=" + c(5) + "},{SITE=" + c(5) + "}"}, {"yes", "<<<" + c(20) + ":{SITE=" + c(23) + "}"}, {"yes", c(20) + ":{SITE=(" + c(21) + ":SIDE=" + c(22) + ")}"},
		{"yes", c(20) + ":{STRENGTH=#0.5}"}, {"no", c(24) + ":{STRENGTH=#0.5}"}, // not a member
		{"no", c(21) + ":{SITE=" + c(23) + "}"},                   // not for these
		{"no", c(20) + ":{SITE=" + c(5) + ",SITE=" + c(23) + "}"}, // twice in a group
		{"no", c(21) + ":{SIDE=" + c(22) + "}"},                   // in a group
		{"no", c(21) + ":SIDE=" + c(22) + ",SIDE=" + c(23)},       // twice
		{"422 incomplete", c(21) + ":SIDE=" + c(5)},               // the release does not have all that the rule names
		{"no", c(20) + ":{STRENGTH=#0}"}, {"no", c(20) + ":{STRENGTH=#-1}"}, {"no", c(20) + ":{STRENGTH=\"1\"}"}, {"no", c(20) + ":{STRENGTH=" + c(5) + "}"},
		{"no", c(20) + ":{SITE=#1}"}, {"no", c(20) + ":{" + c(5) + "=" + c(5) + "}"}, // not an attribute
		{"no", c(20) + ":{SITE=(" + c(20) + ":SIDE=" + c(22) + ")}"}, // inside
		{"no", c(20) + ":{SITE=" + c(5000) + "}"}, {"no", c(20) + ":{SITE=" + c(5)}, {"no", c(20) + ":{}"}, {"no", c(20) + ":SITE=" + c(21) + ":SIDE=" + c(22)},
		{"422 incomplete", c(49) + ":{SITE=" + c(5) + "}"}, // no longer active
		{"422 incomplete", c(20) + ":{SITE=" + c(49) + "}"},
		{"422 not-supported", strings.Repeat(c(20)+":SITE=(", 11) + c(5) + strings.Repeat(")", 11)},
	} {
		w.want(x[0], validate, "url", sct, "code", fill.Replace(x[1]))
	}

	// What it is called, and what is said about it.
	code := fill.Replace(c(20) + ":{SITE=" + c(23) + "}")
	named := func(i int) string {
		status, o := w.get("CodeSystem/$lookup", "system", sct, "code", c(i))
		if status != 200 {
			t.Fatal(o)
		}
		return c(i) + "|" + fmt.Sprint(parameter(o, "display")) + "|"
	}
	text := named(20) + ":{" + sample.Site + "|Made-up site|=" + named(23) + "}"
	_, o := w.get("CodeSystem/$lookup", "system", sct, "code", code)
	if parameter(o, "display") != text || parameter(o, "code") != code {
		t.Errorf("%v, not %s", o, text)
	}
	o = w.want("yes", validate, "url", sct, "code", code, "display", text)
	if parameter(o, "display") != text || parameter(o, "message") != nil {
		t.Errorf("%v", o)
	}
	w.want("no", validate, "url", sct, "code", code, "display", "something else", "lenient-display-validation", "false")

	for _, x := range [][3]string{
		{"equivalent", c(20) + ":{SITE=" + c(23) + "}", c(20) + " : SITE = " + c(23) + "|x|"}, {"equivalent", c(20) + "+" + c(4), c(20)},
		{"equivalent", c(24), c(20) + ":{STRENGTH=#5.0,SITE=" + c(22) + "}"}, {"equivalent", c(24) + ":{SITE=" + c(22) + "}", c(24)},
		{"subsumes", c(20), c(20) + ":{SITE=" + c(23) + "}"}, {"subsumed-by", c(20) + ":{SITE=" + c(23) + "}", c(4)}, {"subsumes", c(20) + ":{SITE=" + c(22) + "}", c(20) + ":{SITE=" + c(23) + "}"},
		{"subsumes", c(24), c(20) + ":{STRENGTH=#5,SITE=" + c(23) + "}"}, {"subsumes", c(4) + ":{SITE=" + c(3) + "}", c(24)}, {"subsumes", c(4), "<<<" + c(20) + ":{SITE=" + c(23) + "}"},
		{"subsumed-by", c(24), c(20) + ":{STRENGTH=#5},{SITE=" + c(22) + "}"}, // not in one group
		{"422 incomplete", c(24), c(20) + ":{STRENGTH=#6,SITE=" + c(22) + "}"}, {"422 incomplete", c(21), c(20) + ":{SITE=" + c(23) + "}"},
		{"subsumed-by", "<<<" + c(20) + ":{SITE=" + c(23) + "}", c(20) + ":{SITE=" + c(23) + "}"}, // only something under it
		{"404 not-found", c(20), c(21) + ":{SITE=" + c(23) + "}"},
	} {
		w.want(x[0], "CodeSystem/$subsumes", "system", sct, "codeA", fill.Replace(x[1]), "codeB", fill.Replace(x[2]))
	}

	one := func(what string) string { return `"compose":{"include":[{"system":"` + sct + `",` + what + `}]}` }
	w.sets(`"url":"http://example.org/list",`+one(`"concept":[{"code":"`+c(5)+`"},{"code":"`+fill.Replace(c(20)+" : { SITE = "+c(23)+" |x| }")+`"}]`),
		`"url":"http://example.org/under",`+one(`"filter":[{"property":"concept","op":"is-a","value":"`+c(4)+`"}]`),
		`"url":"http://example.org/plain",`+one(`"filter":[{"property":"concept","op":"is-a","value":"`+c(4)+`"},{"property":"expressions","op":"=","value":"false"}]`),
		`"url":"http://example.org/both",`+one(`"filter":[{"property":"concept","op":"is-a","value":"`+c(4)+`"},{"property":"expressions","op":"=","value":"true"}]`),
		`"url":"http://example.org/inside","compose":{"include":[{"valueSet":["http://example.org/under"]}],"exclude":[{"valueSet":["http://example.org/list"]}]}`)
	other := fill.Replace(c(20) + ":{SITE=" + c(22) + "}")
	for _, x := range [][3]string{
		{"yes", "http://example.org/list", code}, {"no", "http://example.org/list", other},
		{"422 incomplete", "http://example.org/list", c(20) + "+" + c(4) + ":{SITE=" + c(23) + "}"}, // the same in other words
		{"yes", "http://example.org/under", code}, {"no", "http://example.org/plain", code},
		{"yes", "http://example.org/both", code}, {"no", "http://example.org/inside", code}, {"yes", "http://example.org/inside", other},
		{"no", "http://example.org/under", c(20) + ":{}"}, {"422 incomplete", "http://example.org/under", c(21) + "+" + c(22)},
		{"yes", sct + "?fhir_vs", code}, {"yes", sct + "?fhir_vs=isa/" + c(20), code}, {"no", sct + "?fhir_vs=refset/" + c(0), code},
		{"yes", sct + "?fhir_vs=ecl/<< " + c(20), code}, {"yes", sct + "?fhir_vs=ecl/< " + c(4), code}, {"422 incomplete", sct + "?fhir_vs=ecl/< " + c(20), code},
		{"yes", sct + "?fhir_vs=ecl/<< " + c(24), c(20) + ":{STRENGTH=#5,SITE=" + c(23) + "}"}, {"yes", sct + "?fhir_vs=ecl/*", code}, {"no", sct + "?fhir_vs=ecl/* MINUS << " + c(4), code},
		{"yes", sct + "?fhir_vs=ecl/<< " + c(4) + ": {SITE = << " + c(22) + "}", code}, {"422 incomplete", sct + "?fhir_vs=ecl/<< " + c(4) + ": SITE = << " + c(21), code},
		{"yes", sct + "?fhir_vs=ecl/<< " + c(4) + ": SITE != << " + c(21), code}, {"422 incomplete", sct + "?fhir_vs=ecl/<< " + c(4) + ": [0..1] SITE = *", code},
		{"yes", sct + "?fhir_vs=ecl/^ " + c(0) + " OR << " + c(4), code}, {"422 incomplete", sct + "?fhir_vs=ecl/<! " + c(20), code},
	} {
		w.want(x[0], "ValueSet/$validate-code", "url", fill.Replace(x[1]), "system", sct, "code", fill.Replace(x[2]))
	}
	if status, o := w.get("ValueSet/$expand", "url", "http://example.org/list"); status != 422 || strings.Contains(fmt.Sprint(o), c(20)) {
		t.Errorf("a code is missing from the list, and nothing says so: %d %v", status, o)
	}
	if status, o := w.get("ValueSet/$expand", "url", "http://example.org/both"); status != 200 || !strings.Contains(fmt.Sprint(o), "valueset-unclosed") {
		t.Errorf("%d %v", status, o)
	}
	if status, o := w.get("ValueSet/$expand", "url", "http://example.org/plain"); status != 200 || strings.Contains(fmt.Sprint(o), "valueset-unclosed") {
		t.Errorf("%d %v", status, o)
	}

	// Another version may allow what the one that answers by default does not.
	bad := fill.Replace(c(21) + ":{SITE=" + c(23) + "}")
	w.snomed(sample.SNOMED{Concepts: 120, Date: "20250101", Maps: true})
	w.want("422 incomplete", validate, "url", sct, "code", bad)
	w.want("no", validate, "url", sct, "version", sct+"/900000000000207008/version/20260101", "code", bad)
	w.want("no", validate, "url", sct, "code", c(21)+":") // not in any version

	// Without all codes, nobody can say that something is not allowed.
	change("UPDATE version SET content = 'fragment' WHERE load_id = $1")
	w.want("yes", validate, "url", sct, "version", sct+"/900000000000207008/version/20260101", "code", code)
	w.want("422 incomplete", validate, "url", sct, "version", sct+"/900000000000207008/version/20260101", "code", bad)
	if logs := w.logs.String(); strings.Contains(logs, c(20)) || strings.Contains(logs, "Made-up") {
		t.Error("a code is in the logs")
	}
}

// unfold works out what is under what in another way: it collects everything that is true for an
// expression, until no definition adds more.
type unfold struct {
	id, parentsOf map[string]int
	code          map[int]string
	up            map[int]map[int]bool // also itself
	parents       map[int][]int
	groups        map[int][][]expression.Attribute
	defined       []int
	known         map[string]*meaning
}

type meaning struct {
	is     map[int]bool
	groups [][]expression.Attribute
}

func (u *unfold) fits(high, low []expression.Attribute) bool {
	for _, h := range high {
		if !slices.ContainsFunc(low, func(l expression.Attribute) bool {
			if !u.up[u.id[l.Name]][u.id[h.Name]] || (h.Value == nil) != (l.Value == nil) {
				return false
			}
			if h.Value == nil {
				return strings.TrimSuffix(h.Literal, ".0") == strings.TrimSuffix(l.Literal, ".0")
			}
			return u.covers(h.Value, l.Value)
		}) {
			return false
		}
	}
	return true
}

func (u *unfold) have(all [][]expression.Attribute, low [][]expression.Attribute) bool {
	return !slices.ContainsFunc(all, func(g []expression.Attribute) bool {
		return !slices.ContainsFunc(low, func(l []expression.Attribute) bool { return u.fits(g, l) })
	})
}

func own(e *expression.Expression) (all [][]expression.Attribute) {
	for _, g := range e.Groups {
		all = append(all, g.Attributes)
	}
	return all
}

func (u *unfold) mean(e *expression.Expression) *meaning {
	if m := u.known[e.String()]; m != nil {
		return m
	}
	m := &meaning{map[int]bool{}, own(e)}
	u.known[e.String()] = m
	for _, f := range e.Focus {
		m.groups = append(m.groups, u.groups[u.id[f]]...)
		for a := range u.up[u.id[f]] {
			m.is[a] = true
		}
	}
	for more := true; more; {
		more = false
		for _, d := range u.defined {
			if m.is[d] || slices.ContainsFunc(u.parents[d], func(p int) bool { return !m.is[p] }) || !u.have(u.groups[d], m.groups) {
				continue
			}
			for a := range u.up[d] {
				m.is[a] = true
			}
			more = true
		}
	}
	return m
}

func (u *unfold) covers(high, low *expression.Expression) bool {
	m := u.mean(low)
	return !slices.ContainsFunc(high.Focus, func(f string) bool { return !m.is[u.id[f]] }) && u.have(own(high), m.groups)
}

func TestMadeRandom(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	load := w.snomed(sample.SNOMED{Concepts: 100, Date: "20260101", Rules: true}).Load
	r := random{Rand: rand.New(rand.NewPCG(3, 4))}
	for i := range 100 {
		if i%50 != 49 {
			r.codes = append(r.codes, sample.ID(i, "10"))
		}
	}
	batch := &pgx.Batch{}
	// Everything is allowed, and Side is a kind of Site.
	use := func(a string) string {
		return fmt.Sprintf(`{"Attribute":"%s","Domain":"138875005","Grouped":true,"Most":-1,"InGroup":-1}`, a)
	}
	batch.Queue("UPDATE version SET rules = $2::jsonb WHERE load_id = $1", load, `{"Domains":{"138875005":"*"},"Uses":[`+use(sample.Site)+","+use(sample.Side)+","+use(sample.Strength)+
		`],"Ranges":[{"Attribute":"`+sample.Site+`","Values":"*"},{"Attribute":"`+sample.Side+`","Values":"*"},{"Attribute":"`+sample.Strength+`","Values":"dec()"}]}`)
	batch.Queue("INSERT INTO above SELECT $1, s.id, c.id FROM concept s, concept c WHERE s.load_id = $1 AND c.load_id = $1 AND s.code = $2 AND c.code = $3", load, sample.Site, sample.Side)
	batch.Queue("DELETE FROM relation WHERE load_id = $1", load)
	for i, c := range r.codes {
		if i < 20 {
			continue
		}
		if r.IntN(3) > 0 {
			batch.Queue("UPDATE property SET value = 'true' FROM concept c WHERE property.load_id = $1 AND c.load_id = $1 AND c.id = concept AND c.code = $2 AND property.code = 'sufficientlyDefined'", load, c)
		}
		for range 1 + r.IntN(3) {
			name, to, value := r.one([]string{sample.Site, sample.Side}), r.codes[r.IntN(1+r.IntN(40))], ""
			if r.IntN(4) == 0 {
				name, to, value = sample.Strength, "", r.one([]string{"#1", "#2"})
			}
			batch.Queue("INSERT INTO relation SELECT $1, f.id, k.id, (SELECT id FROM concept WHERE load_id = $1 AND code = $4), nullif($5, ''), $6 FROM concept f, concept k WHERE f.load_id = $1 AND k.load_id = $1 AND f.code = $2 AND k.code = $3", load, c, name, to, value, r.IntN(3))
		}
	}
	if err := w.db.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatal(err)
	}
	u := &unfold{id: map[string]int{}, code: map[int]string{}, up: map[int]map[int]bool{}, parents: map[int][]int{}, groups: map[int][][]expression.Attribute{}, known: map[string]*meaning{}}
	each := func(sql string, to []any, fn func()) {
		rows, err := w.db.Query(t.Context(), sql, load)
		if err == nil {
			_, err = pgx.ForEachRow(rows, to, func() error { fn(); return nil })
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var x, y, group, last, before int
	var code, value string
	var defined bool
	each("SELECT id, code FROM concept WHERE load_id = $1", []any{&x, &code}, func() { u.id[code], u.code[x], u.up[x] = x, code, map[int]bool{x: true} })
	each("SELECT concept, ancestor FROM above WHERE load_id = $1", []any{&x, &y}, func() { u.up[x][y] = true })
	each("SELECT child, parent FROM parent WHERE load_id = $1", []any{&x, &y}, func() { u.parents[x] = append(u.parents[x], y) })
	each("SELECT source, type, coalesce(target, -1), coalesce(value, ''), grp FROM relation WHERE load_id = $1 ORDER BY source, grp", []any{&x, &y, &before, &value, &group}, func() {
		a := expression.Attribute{Name: u.code[y], Literal: value}
		if before >= 0 {
			a.Value = &expression.Expression{Focus: []string{u.code[before]}}
		}
		if n := len(u.groups[x]); n == 0 || group == 0 || group != last {
			u.groups[x] = append(u.groups[x], nil)
		}
		last = group
		n := len(u.groups[x]) - 1
		u.groups[x][n] = append(u.groups[x][n], a)
	})
	each("SELECT concept, value = 'true' FROM property WHERE load_id = $1 AND code = 'sufficientlyDefined' ORDER BY concept", []any{&x, &defined}, func() {
		// A definition that says no more than its only parent is not all of it.
		if defined && len(u.groups[x]) > 0 {
			u.defined = append(u.defined, x)
		}
	})
	u.defined = slices.DeleteFunc(u.defined, func(d int) bool {
		if len(u.parents[d]) != 1 {
			return false
		}
		known := u.known
		u.known = map[string]*meaning{}
		defer func() { u.known = known }()
		return u.have(u.groups[d], u.groups[u.parents[d][0]])
	})
	u.known = map[string]*meaning{}

	var attribute func(depth int) string
	var expr func(depth int) string
	expr = func(depth int) string {
		s := r.one(r.codes)
		if r.IntN(5) == 0 {
			s += "+" + r.one(r.codes)
		}
		var groups []string
		for range r.IntN(3) {
			g := attribute(depth)
			if r.IntN(2) == 0 {
				g += "," + attribute(depth)
			}
			groups = append(groups, "{"+g+"}")
		}
		if len(groups) > 0 {
			s += ":" + strings.Join(groups, ",")
		}
		return s
	}
	attribute = func(depth int) string {
		if r.IntN(5) == 0 {
			return sample.Strength + "=" + r.one([]string{"#1", "#2", "#1.0"})
		}
		v := r.codes[r.IntN(1+r.IntN(40))]
		if depth > 0 && r.IntN(3) == 0 {
			v = "(" + expr(depth-1) + ")"
		}
		return r.one([]string{sample.Site, sample.Side}) + "=" + v
	}
	// wider makes something that is often above e.
	var wider func(e *expression.Expression) *expression.Expression
	higher := func(code string) string {
		var list []string
		for a := range u.up[u.id[code]] {
			if r.IntN(3) > 0 || u.code[a] == code {
				list = append(list, u.code[a])
			}
		}
		slices.Sort(list)
		return r.one(list)
	}
	wider = func(e *expression.Expression) *expression.Expression {
		out := &expression.Expression{}
		for _, f := range e.Focus {
			out.Focus = append(out.Focus, higher(f))
		}
		groups := e.Groups
		if f := u.groups[u.id[e.Focus[0]]]; len(f) > 0 && r.IntN(2) == 0 { // what its focus has
			groups = append(slices.Clone(groups), expression.Group{Attributes: f[0]})
		}
		for _, g := range groups {
			if r.IntN(3) == 0 {
				continue
			}
			one := expression.Group{}
			for _, a := range g.Attributes {
				if len(one.Attributes) > 0 && r.IntN(3) == 0 {
					continue
				}
				if a.Value != nil {
					a.Value = wider(a.Value)
				}
				one.Attributes = append(one.Attributes, a)
			}
			out.Groups = append(out.Groups, one)
		}
		return out
	}
	// defining writes what defines a concept.
	defining := func(d int) string {
		e := &expression.Expression{}
		for _, p := range u.parents[d] {
			e.Focus = append(e.Focus, u.code[p])
		}
		for _, g := range u.groups[d] {
			e.Groups = append(e.Groups, expression.Group{Attributes: g})
		}
		return e.String()
	}
	found := map[string]int{}
	viaDefinition := 0
	for i := range 700 {
		a, b := expr(1), expr(1)
		if i%7 == 0 {
			b = defining(u.defined[r.IntN(len(u.defined))])
		}
		high, err := expression.Parse(a)
		low, err2 := expression.Parse(b)
		if err != nil || err2 != nil {
			t.Fatal(a, b, err, err2)
		}
		if i%4 > 0 {
			high = wider(low)
			a = high.String()
		}
		if i%7 == 0 && i%2 == 0 {
			m := u.mean(low)
			for _, d := range u.defined {
				if m.is[d] {
					a = u.code[d]
					high = &expression.Expression{Focus: []string{a}}
				}
			}
			if slices.ContainsFunc(low.Focus, func(f string) bool { return !u.up[u.id[f]][u.id[a]] }) {
				viaDefinition++
			}
		}
		if i%5 == 0 {
			a, b, high, low = b, a, low, high
		}
		if high.Plain() != "" && low.Plain() != "" {
			continue // the usual way answers
		}
		want := "422 incomplete"
		switch down, up := u.covers(high, low), u.covers(low, high); {
		case down && up:
			want = "equivalent"
		case down:
			want = "subsumes"
		case up:
			want = "subsumed-by"
		}
		found[want]++
		w.want(want, "CodeSystem/$subsumes", "system", sct, "codeA", a, "codeB", b)
	}
	if found["equivalent"] < 30 || found["subsumes"] < 150 || found["subsumed-by"] < 50 || found["422 incomplete"] < 100 || viaDefinition < 20 {
		t.Errorf("there is not enough of each: %v, %d by a definition", found, viaDefinition)
	}

	// A concept and what defines it are the same, so ECL can't say yes about one and no about the other.
	sure := 0
	for range 450 {
		d := u.defined[r.IntN(len(u.defined))]
		near := func() string {
			if r.IntN(2) == 0 {
				return higher(u.code[d])
			}
			return r.one(r.codes[:30])
		}
		var set func(depth int) string
		set = func(depth int) string {
			if depth == 0 || r.IntN(3) == 0 {
				return r.one([]string{"<<", "<<", "<"}) + near()
			}
			if r.IntN(3) == 0 {
				return "(" + set(depth-1) + ": {" + r.one([]string{sample.Site, sample.Side, "*"}) + r.one([]string{"=", "!="}) + r.one([]string{"*", "<<" + r.one(r.codes[:30])}) + "})"
			}
			return "(" + set(depth-1) + r.one([]string{" AND ", " OR ", " MINUS "}) + set(depth-1) + ")"
		}
		address := sct + "?fhir_vs=ecl/" + set(2)
		_, o := w.get("ValueSet/$validate-code", "url", address, "system", sct, "code", u.code[d])
		status, p := w.get("ValueSet/$validate-code", "url", address, "system", sct, "code", defining(d))
		if status == 200 {
			if sure++; parameter(o, "result") != parameter(p, "result") {
				t.Errorf("%s: %v for %s, %v for %s", address, parameter(o, "result"), u.code[d], parameter(p, "result"), defining(d))
			}
		} else if status != 422 {
			t.Errorf("%s: %v", address, p)
		}
	}
	if sure < 100 {
		t.Errorf("only %d answers were certain", sure)
	}
}
