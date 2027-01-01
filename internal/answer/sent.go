package answer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/source"
)

// A question can bring definitions with it: code systems, value sets and maps that are only for this
// question. They are read as a load reads them, and then given to PostgreSQL as a part of each
// question, under the name that the tables of a load would have. So the same SQL answers from them and
// from what is loaded, and nothing is ever written.

// types are the columns of the tables.
var types = map[string]string{
	"concept":  "load_id int, version_id int, id int, code text, display text, inactive boolean, abstract boolean, place boolean",
	"name":     "load_id int, concept int, language text, kind text, value text, preferred text[], acceptable text[]",
	"property": "load_id int, concept int, code text, kind text, value text",
	"relation": "load_id int, source int, type int, target int, value text, grp int",
	"member":   "load_id int, refset int, concept int",
	"parent":   "load_id int, child int, parent int",
	"above":    "load_id int, ancestor int, concept int",
	"search":   "load_id int, concept int, length int, words tsvector",
	"mapping":  "load_id int, map int, grp int, code text, target text, display text, equivalence text, comment text, depends boolean, products jsonb",
}

var sentTable = regexp.MustCompile(fmt.Sprintf(`\b([a-z_]+)_l%d\b`, load.SentID))

// Read reads definitions that came with a question.
func Read(ctx context.Context, list []json.RawMessage) (*load.Sent, error) {
	if len(list) == 0 {
		return nil, nil
	}
	s, err := load.Read(ctx, list)
	switch {
	case err == nil || ctx.Err() != nil:
		return s, err
	case errors.Is(err, load.ErrLarge):
		return nil, &Problem{422, "too-costly", "a code system that came with the question is too large: " + err.Error(), ""}
	}
	return nil, &Problem{422, "invalid", "a definition that came with the question can't be used: " + err.Error(), ""}
}

// with adds the tables of what came with the question, if the SQL uses them.
func (t *Tx) with(sql string, args []any) (string, []any) {
	if t.sent == nil {
		return sql, args
	}
	args = slices.Clone(args)
	var parts, done []string
	for _, m := range sentTable.FindAllStringSubmatch(sql, -1) {
		if slices.Contains(done, m[0]) {
			continue
		}
		done = append(done, m[0])
		args = append(args, t.sent.Tables[m[1]])
		parts = append(parts, fmt.Sprintf("%s AS MATERIALIZED (SELECT * FROM json_to_recordset($%d::text::json) AS x(%s))", m[0], len(args), types[m[1]]))
	}
	if len(parts) == 0 {
		return sql, args
	}
	return "WITH " + strings.Join(parts, ", ") + " " + sql, args
}

func (t *Tx) query(sql string, args ...any) (pgx.Rows, error) {
	sql, args = t.with(sql, args)
	return t.tx.Query(t.ctx, sql, args...)
}

func (t *Tx) row(sql string, args ...any) pgx.Row {
	sql, args = t.with(sql, args)
	return t.tx.QueryRow(t.ctx, sql, args...)
}

// sentVersions adds the versions that came with the question. They replace the same loaded ones.
func (t *Tx) sentVersions(url string, list []Version) []Version {
	if t.sent == nil {
		return list
	}
	for _, s := range t.sent.Versions {
		if s.URL != url && s.Supplements != url {
			continue
		}
		list = slices.DeleteFunc(list, func(v Version) bool { return v.URL == s.URL && v.Version == s.Version })
		list = append(list, Version{
			ID: s.ID, LoadID: load.SentID, URL: s.URL, Version: s.Version, Title: s.Title, Language: s.Language,
			Content: s.Content, Hierarchy: s.Hierarchy, Notice: s.Notice, Unsure: s.Unsure, Properties: s.Properties,
			CaseSensitive: s.CaseSensitive, Concepts: int32(s.Concepts), Searchable: true, Mapped: true, Meanings: s.Meanings,
			Supplements: s.Supplements, SupplementsVersion: s.SupplementsVersion, Global: s.Global,
		})
	}
	return list
}

// sentSets adds the value sets that came with the question.
func (t *Tx) sentSets(url, version string, list []*set) ([]*set, error) {
	if t.sent == nil {
		return list, nil
	}
	for _, r := range t.sent.Resources {
		if r.Type != "ValueSet" || r.URL != url || version != "" && r.Version != version {
			continue
		}
		s, err := readSet(r.JSON)
		if err != nil {
			return nil, err
		}
		list = slices.DeleteFunc(list, func(x *set) bool { return x.Version == s.Version })
		list = append(list, s)
	}
	return list, nil
}

// sentMaps adds the maps that came with the question, if they can fit.
func (t *Tx) sentMaps(a Translate, list []loadedMap) ([]loadedMap, error) {
	if t.sent == nil {
		return list, nil
	}
	var all []struct {
		ID        int32
		URL       string
		Version   string
		SourceSet string `json:"source_set"`
		TargetSet string `json:"target_set"`
		Refused   string
		Groups    []source.MapGroup
	}
	if err := json.Unmarshal([]byte(t.sent.Tables["concept_map"]), &all); err != nil {
		return nil, err
	}
	url, _ := splitVersion(a.URL, "")
	for _, m := range all {
		if url != "" && m.URL != url || url == "" && !slices.ContainsFunc(m.Groups, func(g source.MapGroup) bool {
			return a.Reverse && g.Target == a.System || !a.Reverse && g.Source == a.System
		}) {
			continue
		}
		list = slices.DeleteFunc(list, func(x loadedMap) bool { return x.URL == m.URL && x.Version == m.Version })
		list = append(list, loadedMap{load.SentID, m.ID, m.URL, m.Version, m.SourceSet, m.TargetSet, m.Refused, m.Groups})
	}
	slices.SortStableFunc(list, func(a, b loadedMap) int { return cmp.Compare(a.URL, b.URL) })
	return list, nil
}
