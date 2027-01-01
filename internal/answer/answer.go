// Package answer works out answers about codes. It never says "no" unless the version is complete and the
// question was fully understood. Everything else is a [Problem], which says why nobody can know.
package answer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/load"
)

const (
	snomed = "http://snomed.info/sct"
	icd11  = "http://id.who.int/icd/release/11/mms"
	loinc  = "http://loinc.org"
)

// Problem is why there is no answer. Its text never repeats the code that was asked about.
type Problem struct {
	Status int    // 400, 404 or 422
	Code   string // as in an OperationOutcome
	Text   string
	// Kind is more exact than Code, from HL7's list tx-issue-type, or "".
	Kind string
}

func (p *Problem) Error() string { return p.Text }

func invalid(text string) error     { return &Problem{400, "invalid", text, "invalid-data"} }
func missing(text string) error     { return &Problem{404, "not-found", text, "not-found"} }
func notKnown(text string) error    { return &Problem{422, "incomplete", text, ""} }
func unsupported(text string) error { return &Problem{422, "not-supported", text, ""} }

// badSet is for a value set that can't be understood.
func badSet(text string) error { return &Problem{422, "not-supported", text, "vs-invalid"} }

// Tx answers questions from one state of the database. While it is open, no load can be removed, or a
// code could seem not to exist because its version just went away.
type Tx struct {
	ctx   context.Context
	tx    pgx.Tx
	known map[string][]Version // by URL
	added map[string][]Version // the supplements with this URL, or of the code system with it
	use   []Version            // supplements that someone asked for
	sets  map[string][]*set
	sent  *load.Sent // what came with the question, or nil
	// Choice says which versions this question is about.
	Choice Choice
}

// Choice has versions of code systems, by their address.
type Choice struct {
	Default map[string]string // if no version is named
	Force   map[string]string // also if another one is named
	Check   map[string]string // no answer may come from another one
}

// In runs fn. sent has definitions that are only for this question, and may be nil.
func In(ctx context.Context, db *pgxpool.Pool, sent *load.Sent, fn func(*Tx) error) error {
	return in(ctx, db, pgx.ReadOnly, sent, fn)
}

// InToChange is like In for the questions that change something, of which there is only $closure.
func InToChange(ctx context.Context, db *pgxpool.Pool, sent *load.Sent, fn func(*Tx) error) error {
	return in(ctx, db, pgx.ReadWrite, sent, fn)
}

func in(ctx context.Context, db *pgxpool.Pool, mode pgx.TxAccessMode, sent *load.Sent, fn func(*Tx) error) error {
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{AccessMode: mode}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE ONLY concept IN ACCESS SHARE MODE"); err != nil {
			return err
		}
		return fn(&Tx{ctx: ctx, tx: tx, known: map[string][]Version{}, added: map[string][]Version{}, sets: map[string][]*set{}, sent: sent})
	})
}

// Version is a loaded version of a code system.
type Version struct {
	ID, LoadID                    int32
	URL, Version, Title, Language string
	Content, Hierarchy, Notice    string
	Unsure, Properties            []string
	CaseSensitive                 *bool
	Concepts                      int32
	Searchable, Mapped            bool
	// Meanings says which properties mean status, inactive or deprecated, by their name.
	Meanings map[string]string
	// Supplements is the code system that this one only adds to, or "". See supplement.go.
	Supplements, SupplementsVersion string
	Global                          bool
}

const versionColumns = "id, load_id, url, version, title, language, content, hierarchy, notice, unsure, properties, case_sensitive, concepts, searchable, mapped, meanings, supplements, supplements_version, global"

// Versions returns the loaded versions of one code system, or of all with "". It leaves out supplements.
func (t *Tx) Versions(url string) ([]Version, error) {
	if list, ok := t.known[url]; ok {
		return list, nil
	}
	rows, err := t.query("SELECT "+versionColumns+" FROM version WHERE $1 = '' OR url = $1 OR supplements = $1 ORDER BY url, version, id", url)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Version])
	if err != nil {
		return nil, err
	}
	if url != "" {
		list = t.sentVersions(url, list)
	}
	for _, v := range list {
		if v.Content == "supplement" {
			t.added[url] = append(t.added[url], v)
		}
	}
	list = slices.DeleteFunc(list, func(v Version) bool { return v.Content == "supplement" })
	t.known[url] = list
	return list, nil
}

// resolve finds the version that answers. named may be empty.
func (t *Tx) resolve(url, named string) (Version, error) {
	if v := t.Choice.Force[url]; v != "" {
		named = v
	} else if named == "" {
		named = t.Choice.Default[url]
	}
	v, err := t.choose(url, named)
	if want := t.Choice.Check[url]; err == nil && want != "" && v.Version != want && !matches(v.Version, want) {
		return Version{}, &Problem{422, "incomplete", "the answer would come from another version of the code system than the one to check for", "version-error"}
	}
	return v, err
}

func (t *Tx) choose(url, named string) (Version, error) {
	list, err := t.Versions(url)
	if err != nil {
		return Version{}, err
	}
	if len(list) == 0 {
		if slices.ContainsFunc(t.added[url], func(v Version) bool { return v.URL == url }) {
			return Version{}, unsupported("this is a supplement, which only adds to another code system; ask about that one")
		}
		return Version{}, missing("this code system is not loaded")
	}
	if named == "" {
		err := t.row("SELECT version FROM default_version WHERE url = $1", url).Scan(&named)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Version{}, err
		}
		if err == nil {
			if v, ok := pick(list, named); ok {
				return v, nil
			}
			return Version{}, notKnown("the version that the administrator chose for this code system is not loaded")
		}
		if url == snomed {
			for _, v := range list {
				if edition(v.Version) != edition(list[0].Version) {
					return Version{}, notKnown("several editions of SNOMED CT are loaded, and the administrator has not chosen which one answers when none is named")
				}
			}
		}
		return newest(list), nil
	}
	if v, ok := pick(list, named); ok {
		return v, nil
	}
	return Version{}, missing("this version of the code system is not loaded")
}

func pick(list []Version, named string) (Version, bool) {
	var same []Version
	for _, v := range list {
		if v.Version == named {
			return v, true
		}
		if v.URL == snomed && edition(v.Version) == named || matches(v.Version, named) {
			same = append(same, v)
		}
	}
	if len(same) == 0 {
		return Version{}, false
	}
	return newest(same), true
}

// matches reports whether a version fits a pattern such as 1.x, 1.2.* or 1.x.x. An x stands for one part,
// and the last one for all that follow.
func matches(version, pattern string) bool {
	want := strings.Split(pattern, ".")
	wild := func(s string) bool { return s == "x" || s == "X" || s == "*" }
	if !slices.ContainsFunc(want, wild) {
		return false
	}
	have := strings.Split(version, ".")
	if len(have) < len(want) || len(have) > len(want) && !wild(want[len(want)-1]) {
		return false
	}
	for i, w := range want {
		if !wild(w) && w != have[i] {
			return false
		}
	}
	return true
}

// Check reports whether a version, or an edition of SNOMED CT, is among the loaded ones.
func Check(list []Version, named string) bool { _, ok := pick(list, named); return ok }

func edition(version string) string {
	e, _, _ := strings.Cut(version, "/version/")
	return e
}

func newest(list []Version) Version {
	return slices.MaxFunc(list, func(a, b Version) int {
		return cmp.Or(compare(a.Version, b.Version), cmp.Compare(a.ID, b.ID))
	})
}

// compare compares versions so that 2.9 comes before 2.10.
func compare(a, b string) int {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	number := func(s string) (string, string) {
		i := 0
		for i < len(s) && digit(s[i]) {
			i++
		}
		return strings.TrimLeft(s[:i], "0"), s[i:]
	}
	for a != "" && b != "" {
		if digit(a[0]) && digit(b[0]) {
			var x, y string
			x, a = number(a)
			y, b = number(b)
			if c := cmp.Or(cmp.Compare(len(x), len(y)), cmp.Compare(x, y)); c != 0 {
				return c
			}
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

// Concept is a code that was found.
type Concept struct {
	ID                        int32
	Code, Display             string
	Inactive, Abstract, Place bool

	made *made // if it is made of several codes. Then ID is -1
}

func (t *Tx) find(v Version, where string, code string) (*Concept, error) {
	rows, err := t.query(fmt.Sprintf("SELECT id, code, display, inactive, abstract, place FROM concept_l%d WHERE load_id = $1 AND version_id = $2 AND %s LIMIT 1", v.LoadID, where), v.LoadID, v.ID, code)
	if err != nil {
		return nil, err
	}
	c, err := pgx.CollectOneRow(rows, pgx.RowToStructByPos[Concept])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

// lookup finds a code. It returns nil only if the code certainly does not exist. named says that the
// caller asked for this very version, so that other loaded ones don't matter.
func (t *Tx) lookup(v Version, named bool, code string) (*Concept, error) {
	if code == "" || len(code) > 1000 || strings.IndexByte(code, 0) >= 0 {
		return nil, invalid("the code is empty or not valid")
	}
	if v.URL == snomed && strings.Trim(code, "0123456789") != "" {
		return t.make(v, named, code)
	}
	c, err := t.find(v, "code = $3", code)
	if err != nil {
		return nil, err
	}
	if c == nil && (v.CaseSensitive == nil || !*v.CaseSensitive) {
		if c, err = t.find(v, "lower(code) = lower($3)", code); err != nil {
			return nil, err
		}
		if c != nil && v.CaseSensitive == nil {
			return nil, notKnown("the code is there with other capital letters, and the publisher does not say whether they matter")
		}
	}
	if c != nil {
		if c.Place {
			return nil, unsupported("this is a place in the hierarchy, which has no code")
		}
		return c, nil
	}
	switch {
	case v.URL == icd11 && strings.ContainsAny(code, "&/"):
		return nil, unsupported("codes of ICD-11 that are made of several codes are not supported yet")
	case v.Content != "complete":
		return nil, notKnown("the code was not found, but not all codes of this code system are loaded")
	}
	for _, start := range v.Unsure {
		if len(code) >= len(start) && strings.EqualFold(code[:len(start)], start) {
			return nil, notKnown("the code was not found, but the files of the publisher don't list all codes of this kind")
		}
	}
	if extra, err := t.inSupplement(v, code); err != nil {
		return nil, err
	} else if extra {
		return nil, notKnown("the code system does not have this code, but a supplement of it does")
	}
	if !named {
		list, err := t.Versions(v.URL)
		if err != nil {
			return nil, err
		}
		for _, other := range list {
			if other.ID == v.ID {
				continue
			}
			if c, err := t.find(other, "code = $3", code); err != nil {
				return nil, err
			} else if c != nil {
				return nil, notKnown("the code is not in the version that answers when none is named, but in another one that is loaded; name the version")
			}
		}
	}
	return nil, nil
}

// Why the answer is "no", as in HL7's list tx-issue-type.
const (
	NoCode   = "invalid-code" // there is no such code
	NotInSet = "not-in-vs"
)

// Result is a certain answer. With NotInSet, Concept can be there too.
type Result struct {
	Yes     bool
	Why     string // if not, or if there is something to say
	Reason  string // if not: NoCode or NotInSet
	Concept *Concept
	Version Version
}

// Exists answers whether a code system has a code.
func (t *Tx) Exists(url, version, code string) (Result, error) {
	v, err := t.resolve(url, version)
	if err != nil {
		return Result{}, err
	}
	if _, err := t.supplements(v); err != nil {
		return Result{}, err
	}
	c, err := t.lookup(v, version != "", code)
	if err != nil {
		return Result{}, err
	}
	if c == nil {
		return Result{Why: "this code does not exist in this version of the code system", Reason: NoCode, Version: v}, nil
	}
	return Result{Yes: true, Concept: c, Version: v}, nil
}

// HasName reports whether a text is a name of a code, and whether it is one in one of these languages.
// Without languages, or if nothing says which language a name is in, it is.
func (t *Tx) HasName(r Result, text string, languages []string) (has, fits bool, err error) {
	same := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	check := func(name, language string) {
		if same(text) == same(name) {
			has = true
			fits = fits || len(languages) == 0 || language == "" || slices.ContainsFunc(languages, func(want string) bool {
				want, _, _ = strings.Cut(want, "-x-sctlang-")
				return sameLanguage(language, want)
			})
		}
	}
	if check(r.Concept.Display, r.Version.Language); fits {
		return
	}
	if r.Concept.made != nil {
		text, err := t.Display(r, languages)
		check(text, "")
		return has, fits, err
	}
	names, err := t.names(r.Version, []int32{r.Concept.ID})
	for _, n := range names[r.Concept.ID] {
		check(n.Text, n.Language)
	}
	return has, fits, err
}

// Display returns what a code is called in the first of the languages that there is a name in.
func (t *Tx) Display(r Result, languages []string) (string, error) {
	if len(languages) == 0 {
		return r.Concept.Display, nil
	}
	if r.Concept.made != nil {
		return r.Concept.made.display(languages)
	}
	names, err := t.names(r.Version, []int32{r.Concept.ID})
	return display(r.Version, r.Concept.Display, names[r.Concept.ID], languages), err
}

// Subsumes answers how a relates to b: equivalent, subsumes, subsumed-by or not-subsumed.
func (t *Tx) Subsumes(url, version, a, b string) (string, error) {
	v, err := t.resolve(url, version)
	if err != nil {
		return "", err
	}
	var both [2]*Concept
	for i, code := range []string{a, b} {
		if both[i], err = t.lookup(v, version != "", code); err != nil {
			return "", err
		}
		if both[i] == nil {
			return "", missing("one of the codes does not exist in this version of the code system")
		}
	}
	if both[0].made != nil || both[1].made != nil {
		return t.compare(v, both[0], both[1])
	}
	if both[0].ID == both[1].ID {
		return "equivalent", nil
	}
	if v.Hierarchy != "is-a" {
		return "", unsupported("the files of this code system don't say which code is under which")
	}
	var up, down bool
	err = t.row(fmt.Sprintf(`SELECT EXISTS (SELECT FROM above_l%[1]d WHERE load_id = $1 AND ancestor = $2 AND concept = $3),
		EXISTS (SELECT FROM above_l%[1]d WHERE load_id = $1 AND ancestor = $3 AND concept = $2)`, v.LoadID), v.LoadID, both[0].ID, both[1].ID).Scan(&up, &down)
	switch {
	case err != nil:
		return "", err
	case up && down:
		return "equivalent", nil
	case up:
		return "subsumes", nil
	case down:
		return "subsumed-by", nil
	case v.Content != "complete":
		return "", notKnown("not all codes of this code system are loaded, so one may be under the other all the same")
	}
	return "not-subsumed", nil
}
