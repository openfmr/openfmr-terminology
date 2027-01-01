// Package admin is a page in the browser to load, choose and remove code systems. It runs apart from
// the FHIR server, which can only read the database.
package admin

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/answer"
	"github.com/openfmr/openfmr-terminology/internal/feed"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/store"
)

//go:embed pages.html style.css
var files embed.FS

// Server shows the pages.
type Server struct {
	DB   *pgxpool.Pool
	Read *pgxpool.Pool // for searches: it can change nothing and gives up on slow questions
	Log  *slog.Logger
	// Login is nil for the test login, which lets everyone in and only answers on this computer.
	Login *Login
	// UploadDir is where files wait until they are loaded. "" is the usual folder for temporary files.
	UploadDir string
	// Feed is the address of a publisher's list of releases, or "", and Access is what the publisher needs.
	Feed   string
	Access feed.Access

	sessions sessions
	job      job
	pages    *template.Template
}

// job is the load that this program runs. There is only one at a time.
type job struct {
	mu      sync.Mutex
	busy    bool
	stage   string // what it does before the load starts, with how far it is
	done    int64
	total   int64
	cancel  context.CancelFunc
	said    string // what went wrong with the last one, if it did not get as far as the list of loads
	running sync.WaitGroup
}

func (j *job) tell(stage string, done, total int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stage, j.done, j.total = stage, done, total
}

// begin takes the only place for a load, if it is free. end gives it back.
func (s *Server) begin(ctx context.Context) (_ context.Context, end func(said string), ok bool) {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	if s.job.busy {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(ctx)
	s.job.busy, s.job.said, s.job.stage, s.job.cancel = true, "", "", cancel
	s.job.running.Add(1)
	return ctx, func(said string) {
		cancel()
		s.job.mu.Lock()
		s.job.busy, s.job.said, s.job.stage = false, said, ""
		s.job.mu.Unlock()
		s.job.running.Done()
	}, true
}

// Wait waits for a load to end.
func (s *Server) Wait() { s.job.running.Wait() }

// Handler returns the handler for all addresses. Loads stop when ctx ends.
func (s *Server) Handler(ctx context.Context) http.Handler {
	s.pages = template.Must(template.New("").Funcs(template.FuncMap{
		"time": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") + " UTC" },
		"part": func(done, total int64) int64 {
			if total <= 0 {
				return 0
			}
			return min(100, done*100/total)
		},
		"formats": func() []format { return formats },
		"feed":    func() bool { return s.Feed != "" },
		"size": func(n int64) string {
			if n <= 0 {
				return "unknown"
			}
			return fmt.Sprintf("%.1f\u00a0MB", float64(n)/1e6)
		},
	}).ParseFS(files, "pages.html"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "style.css") })
	mux.HandleFunc("GET /login", s.loginPage)
	if s.Login == nil {
		mux.HandleFunc("POST /login/test", func(w http.ResponseWriter, r *http.Request) { s.enter(w, r, "Test login") })
	} else {
		mux.HandleFunc("GET /login/start", s.startLogin)
		mux.HandleFunc("GET /login/done", s.finishLogin)
	}
	for path, h := range map[string]func(http.ResponseWriter, *http.Request, string){
		"GET /{$}":           s.home,
		"GET /load":          s.chooseFormat,
		"GET /load/{format}": s.loadForm,
		"GET /search":        s.search,
		"POST /search":       s.search,
		"GET /remove/{load}": s.confirmRemove,
		"POST /load/{format}": func(w http.ResponseWriter, r *http.Request, who string) {
			s.upload(ctx, w, r, who)
		},
		"GET /feed":         s.offers,
		"GET /feed/release": s.confirmOffer,
		"POST /feed/release": func(w http.ResponseWriter, r *http.Request, who string) {
			s.loadOffer(ctx, w, r, who)
		},
		"POST /feed/stop":     s.stopDownload,
		"POST /remove/{load}": s.remove,
		"POST /stop/{load}":   s.stop,
		"POST /default":       s.choose,
		"POST /logout":        s.logout,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			who, ok := s.who(r)
			if !ok {
				if r.Method == "GET" {
					http.Redirect(w, r, "/login", http.StatusSeeOther)
				} else {
					s.fail(w, "", http.StatusUnauthorized, "You are no longer logged in. Log in, and do it again.")
				}
				return
			}
			h(w, r, who)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		s.fail(w, "", http.StatusNotFound, "There is no such page.")
	})
	foreign := http.NewCrossOriginProtection()
	foreign.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.fail(w, "", http.StatusForbidden, "This came from another website, and was refused.")
	}))
	return s.guard(foreign.Handler(mux))
}

// guard adds headers and refuses requests for another host. Without that, a website could point its own
// name at this computer and use the test login.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if s.Login != nil && s.Login.address.Scheme == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.URL.Path != "/healthz" && !s.host(r) {
			http.Error(w, "this address is not the one that was set up", http.StatusMisdirectedRequest)
			return
		}
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Log.Error("the program has a mistake", "route", r.Pattern)
				s.fail(w, "", http.StatusInternalServerError, "The program has a mistake.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) host(r *http.Request) bool {
	if s.Login != nil {
		return strings.EqualFold(r.Host, s.Login.address.Host)
	}
	// A proxy would let others use the test login.
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip"} {
		if r.Header.Get(name) != "" {
			return false
		}
	}
	return Local(r.Host)
}

// Local reports whether an address with or without a port is this computer.
func Local(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

type page struct {
	Title, Who string
	Refresh    bool
	Body       any
}

func (s *Server) show(w http.ResponseWriter, status int, name string, p page) {
	var b bytes.Buffer
	if err := s.pages.ExecuteTemplate(&b, name, p); err != nil {
		s.Log.Error("a page could not be made", "page", name, "error", err.Error())
		http.Error(w, "the page could not be made", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

func (s *Server) fail(w http.ResponseWriter, who string, status int, text string) {
	s.show(w, status, "problem", page{Title: "That did not work", Who: who, Body: text})
}

func (s *Server) broken(w http.ResponseWriter, r *http.Request, who string, err error) {
	if r.Context().Err() == nil {
		s.Log.Error("the database reported an error", "route", r.Pattern, "error", err.Error())
	}
	s.fail(w, who, http.StatusServiceUnavailable, "The database did not answer as it should. The log says more.")
}

// system is a code system with all its loaded versions.
type system struct {
	URL, Title string
	Versions   []version
	Chosen     string
	Editions   []string // of SNOMED CT: choosing one lets its newest version answer
}

type version struct {
	store.Version
	Chosen bool
}

func (s *Server) systems(ctx context.Context) ([]system, error) {
	all, err := store.Versions(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	chosen, err := store.Defaults(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	var list []system
	for _, v := range all {
		if len(list) == 0 || list[len(list)-1].URL != v.URL {
			list = append(list, system{URL: v.URL, Title: v.Title, Chosen: chosen[v.URL]})
		}
		one := &list[len(list)-1]
		one.Versions = append(one.Versions, version{v, chosen[v.URL] == v.Version && v.Version != ""})
		if e, _, ok := strings.Cut(v.Version, "/version/"); ok && !slices.Contains(one.Editions, e) {
			one.Editions = append(one.Editions, e)
		}
	}
	// Of a chosen edition, the newest version answers. They are sorted.
	for _, x := range list {
		for i := len(x.Versions) - 1; i >= 0 && x.Chosen != ""; i-- {
			if strings.HasPrefix(x.Versions[i].Version.Version, x.Chosen+"/version/") {
				x.Versions[i].Chosen = true
				break
			}
		}
	}
	return list, nil
}

func (s *Server) home(w http.ResponseWriter, r *http.Request, who string) {
	loads, err := store.Loads(r.Context(), s.DB)
	if err != nil {
		s.broken(w, r, who, err)
		return
	}
	systems, err := s.systems(r.Context())
	if err != nil {
		s.broken(w, r, who, err)
		return
	}
	maps, err := store.Maps(r.Context(), s.DB)
	if err != nil {
		s.broken(w, r, who, err)
		return
	}
	s.job.mu.Lock()
	busy, said, stage, done, total := s.job.busy, s.job.said, s.job.stage, s.job.done, s.job.total
	s.job.mu.Unlock()
	var running, ended []store.Load
	for _, l := range loads {
		if l.State == "running" {
			running = append(running, l)
		} else {
			ended = append(ended, l)
		}
	}
	var failed *store.Load // only if it was the last one
	if len(running) == 0 && len(ended) > 0 && ended[0].State == "failed" {
		failed = &ended[0]
	}
	s.show(w, 200, "home", page{Title: "Code systems", Who: who, Refresh: busy || len(running) > 0, Body: map[string]any{
		"Starting": busy && len(running) == 0, "Stage": stage, "Done": done, "Total": total, "Said": said, "Failed": failed, "Running": running, "Systems": systems, "Maps": maps, "Ended": ended}})
}

func (s *Server) number(w http.ResponseWriter, r *http.Request, who string) (int32, bool) {
	n, err := strconv.ParseInt(r.PathValue("load"), 10, 32)
	if err != nil {
		s.fail(w, who, http.StatusNotFound, "There is no such load.")
	}
	return int32(n), err == nil
}

func (s *Server) confirmRemove(w http.ResponseWriter, r *http.Request, who string) {
	id, ok := s.number(w, r, who)
	if !ok {
		return
	}
	systems, err := s.systems(r.Context())
	if err != nil {
		s.broken(w, r, who, err)
		return
	}
	loads, err := store.Loads(r.Context(), s.DB)
	if err != nil {
		s.broken(w, r, who, err)
		return
	}
	i := slices.IndexFunc(loads, func(l store.Load) bool { return l.ID == id && l.State == "done" })
	var brought []version
	for _, x := range systems {
		for _, v := range x.Versions {
			if v.LoadID == id {
				brought = append(brought, v)
			}
		}
	}
	if i < 0 && len(brought) == 0 {
		s.fail(w, who, http.StatusNotFound, "There is no such load that could be removed.")
		return
	}
	s.show(w, 200, "remove", page{Title: fmt.Sprintf("Remove load %d?", id), Who: who, Body: map[string]any{"ID": id, "Versions": brought}})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request, who string) {
	s.change(w, r, who, "removed", "There is no such load that could be removed.", load.Remove)
}

func (s *Server) stop(w http.ResponseWriter, r *http.Request, who string) {
	s.change(w, r, who, "asked to stop", "This load is not running any more.", load.Stop)
}

func (s *Server) change(w http.ResponseWriter, r *http.Request, who, did, none string, do func(context.Context, *pgxpool.Pool, int32) (bool, error)) {
	id, ok := s.number(w, r, who)
	if !ok {
		return
	}
	// Someone who closes the browser does not stop it halfway.
	switch ok, err := do(context.WithoutCancel(r.Context()), s.DB, id); {
	case err != nil:
		s.broken(w, r, who, err)
	case !ok:
		s.fail(w, who, http.StatusConflict, none)
	default:
		s.Log.Info("a load was "+did, "load", id, "by", who)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

// choose sets the version that answers when none is named.
func (s *Server) choose(w http.ResponseWriter, r *http.Request, who string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	address, named := r.PostFormValue("url"), r.PostFormValue("version")
	if named == "" {
		if err := store.ForgetDefault(r.Context(), s.DB, address); err != nil {
			s.broken(w, r, who, err)
			return
		}
	} else {
		var list []answer.Version
		if err := answer.In(r.Context(), s.Read, nil, func(t *answer.Tx) (err error) { list, err = t.Versions(address); return }); err != nil {
			s.broken(w, r, who, err)
			return
		}
		if address == "" || !answer.Check(list, named) {
			s.fail(w, who, http.StatusConflict, "This version is not loaded any more.")
			return
		}
		if err := store.SetDefault(r.Context(), s.DB, address, named); err != nil {
			s.broken(w, r, who, err)
			return
		}
	}
	s.Log.Info("the version that answers was chosen", "system", address, "version", named, "by", who)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// search looks for codes. The text is never in the address, which browsers and proxies remember.
func (s *Server) search(w http.ResponseWriter, r *http.Request, who string) {
	systems, err := s.systems(r.Context())
	if err != nil {
		s.broken(w, r, who, err)
		return
	}
	body := map[string]any{"Systems": systems}
	if r.Method == "POST" {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		chosen, typed := r.PostFormValue("version"), r.PostFormValue("text")
		body["Chosen"], body["Text"] = chosen, typed
		var from *version
		for _, x := range systems {
			for _, v := range x.Versions {
				if strconv.Itoa(int(v.ID)) == chosen {
					from = &v
				}
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var found answer.Page
		if from == nil {
			err = errors.New("choose a version that is loaded")
		} else if strings.TrimSpace(typed) == "" {
			err = errors.New("type the start of a few words, or a code")
		} else {
			err = answer.In(ctx, s.Read, nil, func(t *answer.Tx) (err error) {
				found, err = t.Expand(answer.Expansion{System: from.URL, SystemVersion: from.Version.Version, Filter: typed, Count: 50, Names: true})
				return
			})
		}
		var p *answer.Problem
		switch {
		case err == nil:
			body["Found"] = found
		case errors.As(err, &p):
			body["Problem"] = p.Text
		case answer.TooSlow(err):
			body["Problem"] = "this takes too long; type more letters"
		case from == nil || strings.TrimSpace(typed) == "":
			body["Problem"] = err.Error()
		default:
			s.broken(w, r, who, err)
			return
		}
	}
	s.show(w, 200, "search", page{Title: "Search", Who: who, Body: body})
}

// ParseAddress checks the address under which people reach the page.
func ParseAddress(text string) (*url.URL, error) {
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" ||
		u.Scheme != "https" && (u.Scheme != "http" || !Local(u.Host)) {
		return nil, errors.New("the address of the page must look like https://terminology-admin.example.org")
	}
	u.Path = ""
	return u, nil
}
