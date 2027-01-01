// Package server answers FHIR R4 requests about codes.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/answer"
	"github.com/openfmr/openfmr-terminology/internal/fhirxml"
	"github.com/openfmr/openfmr-terminology/internal/load"
)

const (
	maxBody = 1 << 20
)

// Timeout is how long an answer may take. The OpenFMR engine waits 5 seconds, and then asks nothing
// for a while, so a clear "too costly" must come before that.
var Timeout = 3500 * time.Millisecond

// Server answers requests.
type Server struct {
	DB    *pgxpool.Pool
	Log   *slog.Logger
	Token string // "" lets everyone read
	// Closures is for $closure, which has to keep something. Without it, nothing can be changed.
	Closures *pgxpool.Pool
	// Release is the version of this program.
	Release string
	started time.Time
}

type handler func(t *answer.Tx, p params) (any, error)

// Handler returns the handler for all addresses.
func (s *Server) Handler() http.Handler {
	s.started = time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if s.DB.Ping(ctx) != nil {
			http.Error(w, "the database does not answer", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /fhir/metadata", s.metadata)
	for path, h := range map[string]handler{
		"/fhir/CodeSystem/$validate-code": validateCode,
		"/fhir/CodeSystem/$lookup":        lookup,
		"/fhir/CodeSystem/$subsumes":      subsumes,
		"/fhir/ValueSet/$validate-code":   validateInSet,
		"/fhir/ValueSet/$expand":          expand,
		"/fhir/ConceptMap/$translate":     translate,
	} {
		mux.Handle("GET "+path, s.answer(h))
		mux.Handle("POST "+path, s.answer(h))
	}
	for _, path := range []string{"/fhir/$closure", "/fhir/ConceptMap/$closure"} { // FHIR names both
		if s.Closures != nil {
			mux.Handle("POST "+path, s.with(s.Closures, answer.InToChange, closure))
			continue
		}
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, _ *http.Request) {
			s.problem(w, &answer.Problem{Status: 422, Code: "not-supported", Text: "this server was started without $closure; the option is serve -closure"})
		})
	}
	mux.Handle("GET /fhir/CodeSystem", s.answer(searchCodeSystems))
	mux.Handle("GET /fhir/ValueSet", s.answer(search("ValueSet")))
	mux.Handle("GET /fhir/ConceptMap", s.answer(search("ConceptMap")))
	mux.Handle("GET /fhir/CodeSystem/{id}", s.answer(readCodeSystem))
	mux.Handle("GET /fhir/ValueSet/{id}", s.answer(readOne("ValueSet")))
	mux.Handle("GET /fhir/ConceptMap/{id}", s.answer(readOne("ConceptMap")))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		s.problem(w, &answer.Problem{Status: 404, Code: "not-supported", Text: "this server does not answer this address or method; see /fhir/metadata"})
	})
	return s.watch(mux)
}

type recorder struct {
	http.ResponseWriter
	status int
	xml    bool // the caller wants XML
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	return r.ResponseWriter.Write(b)
}

// watch logs requests, by the pattern of the address and never the address itself. A code can say
// something about a patient.
func (s *Server) watch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, rec := time.Now(), &recorder{ResponseWriter: w}
		rec.xml, _ = wantsXML(r.URL.Query().Get("_format"), r) // also for problems before the question is read
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		defer func() {
			if v := recover(); v != nil {
				// Not v itself, which could have a part of the request.
				s.Log.Error("the program has a mistake", "route", r.Pattern)
				if rec.status == 0 {
					s.problem(rec, &answer.Problem{Status: 500, Code: "exception", Text: "the server has a mistake"})
				}
			}
			if r.Pattern != "GET /healthz" && r.Pattern != "GET /readyz" {
				s.Log.Info("request", "route", r.Pattern, "status", rec.status, "ms", time.Since(start).Milliseconds())
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

func (s *Server) allowed(r *http.Request) bool {
	if s.Token == "" {
		return true
	}
	kind, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	a, b := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(s.Token))
	return strings.EqualFold(kind, "Bearer") && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func (s *Server) answer(h handler) http.Handler { return s.with(s.DB, answer.In, h) }

type run func(context.Context, *pgxpool.Pool, *load.Sent, func(*answer.Tx) error) error

func (s *Server) with(db *pgxpool.Pool, in run, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.allowed(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			s.problem(w, &answer.Problem{Status: 401, Code: "login", Text: "a valid token is needed"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), Timeout)
		defer cancel()
		p, err := read(w, r)
		if err == nil {
			err = p.format(w, r)
		}
		var result any
		var sent *load.Sent
		if err == nil {
			sent, err = answer.Read(ctx, p.sent)
		}
		if err == nil {
			err = in(ctx, db, sent, func(t *answer.Tx) error {
				var err error
				if t.Choice, err = p.choice(); err != nil {
					return err
				}
				if result, err = h(t, p); err == nil {
					err = p.unused()
				}
				return err
			})
		}
		if err != nil {
			s.failed(w, r, err)
			return
		}
		write(w, 200, result)
	})
}

func (s *Server) failed(w http.ResponseWriter, r *http.Request, err error) {
	var p *answer.Problem
	var e *pgconn.PgError
	switch {
	case errors.As(err, &p):
	case r.Context().Err() != nil:
		p = &answer.Problem{Status: 422, Code: "timeout", Text: "the caller left"}
	case answer.TooSlow(err):
		p = &answer.Problem{Status: 422, Code: "too-costly", Text: "the answer would take too long"}
	case errors.As(err, &e):
		// Only the code: the message can have values.
		s.Log.Error("the database reported an error", "route", r.Pattern, "code", e.Code)
		p = &answer.Problem{Status: 500, Code: "exception", Text: "the database reported an error"}
		if strings.HasPrefix(e.Code, "57") || strings.HasPrefix(e.Code, "53") {
			p.Status, p.Code = 503, "transient"
		}
	default:
		s.Log.Error("the database does not answer", "route", r.Pattern)
		p = &answer.Problem{Status: 503, Code: "transient", Text: "the database does not answer"}
	}
	s.problem(w, p)
}

func (s *Server) problem(w http.ResponseWriter, p *answer.Problem) {
	one := issue("error", p.Code, p.Kind, p.Text, "")
	one["diagnostics"] = p.Text
	write(w, p.Status, object{"resourceType": "OperationOutcome", "issue": []object{one}})
}

// issue makes an issue of an OperationOutcome. kind is from HL7's list tx-issue-type, and place says which
// part of the question it is about. Both can be "".
func issue(severity, code, kind, text, place string) object {
	details := object{"text": text}
	if kind != "" {
		details["coding"] = []object{{"system": "http://hl7.org/fhir/tools/CodeSystem/tx-issue-type", "code": kind}}
	}
	o := object{"severity": severity, "code": code, "details": details}
	if place != "" {
		o["location"], o["expression"] = []string{place}, []string{place}
	}
	return o
}

type object = map[string]any

func write(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	kind := "application/fhir+json; charset=utf-8"
	if r, ok := w.(*recorder); ok && r.xml {
		x, err := fhirxml.FromJSON(b)
		if err != nil { // a loaded resource can have parts that its publisher took from another version of FHIR
			r.xml = false
			write(w, 406, object{"resourceType": "OperationOutcome", "issue": []object{issue("error", "not-supported", "", "the answer can't be written as XML of FHIR R4, so ask for JSON: "+err.Error(), "")}})
			return
		}
		b, kind = x, "application/fhir+xml; charset=utf-8"
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
