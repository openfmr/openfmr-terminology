package load

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/openfmr/openfmr-terminology/internal/source"
)

// SentID is the load that definitions have which came with a question. No real load gets this far.
const SentID = math.MaxInt32

// ErrLarge says that definitions in a question are too large to answer from.
var ErrLarge = errors.New("too many codes are under others")

// A code system in which all codes are in one line has the square of their number of these, so a small
// request could ask for a lot of work.
const maxSentPairs = 200_000

// Sent is what came with a question, as the lines that a load of it would have. It is never saved.
type Sent struct {
	Versions []SentVersion
	// Tables has the lines of each table, as a JSON list of objects.
	Tables map[string]string
	// Resources are the value sets and maps.
	Resources []source.Resource
}

// SentVersion is a version of a code system that came with a question.
type SentVersion struct {
	source.System
	ID       int32
	Concepts int
}

// Read reads definitions that came with a question, in the same way as a load does.
func Read(ctx context.Context, list []json.RawMessage) (*Sent, error) {
	l := &loader{id: SentID, format: "fhir", members: map[[2]int32]struct{}{}}
	l.ctx, l.cancel = context.WithCancelCause(ctx)
	defer l.cancel(nil)
	if err := source.Resources(list, l); err != nil {
		return nil, err
	}
	if len(l.names) > 0 {
		if _, err := l.hierarchy(); err != nil {
			return nil, err
		}
	}
	s := &Sent{Tables: map[string]string{}}
	for _, v := range l.versions {
		v.Properties = append([]string{}, slices.Sorted(maps.Keys(v.has))...)
		s.Versions = append(s.Versions, SentVersion{v.System, v.id, v.concepts})
	}
	for i, t := range tables {
		if i == tableResource {
			for _, line := range l.batches[i] {
				s.Resources = append(s.Resources, source.Resource{Type: line[1].(string), URL: line[2].(string), Version: line[3].(string), JSON: []byte(line[4].(string))})
			}
			continue
		}
		lines := make([]map[string]any, 0, len(l.batches[i]))
		for _, line := range l.batches[i] {
			one := map[string]any{}
			for n, column := range t.columns {
				switch v := line[n].(type) {
				case pgtype.TSVector:
					one[column] = vector(v)
				case []byte:
					if v != nil {
						one[column] = json.RawMessage(v)
					}
				default:
					one[column] = v
				}
			}
			lines = append(lines, one)
		}
		b, err := json.Marshal(lines)
		if err != nil {
			return nil, err
		}
		s.Tables[t.name] = string(b)
	}
	return s, nil
}

// vector writes a tsvector as PostgreSQL reads it.
func vector(v pgtype.TSVector) string {
	var list []string
	for _, x := range v.Lexemes {
		list = append(list, "'"+strings.NewReplacer(`\`, `\\`, "'", "''").Replace(x.Word)+"'")
	}
	return strings.Join(list, " ")
}

// sent starts a version that came with a question.
func (l *loader) sent(s source.System) (bool, error) {
	if slices.ContainsFunc(l.versions, func(v version) bool { return v.URL == s.URL && v.Version == s.Version }) {
		return false, errors.New("the same version is there twice")
	}
	v := version{System: s, id: int32(SentID - len(l.versions)), has: map[string]bool{}}
	for _, p := range s.Properties {
		v.has[p] = true
	}
	l.versions = append(l.versions, v)
	l.codes = map[string]int32{}
	return true, nil
}
