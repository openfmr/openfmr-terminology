package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	sessionTime = 8 * time.Hour
	loginTime   = 10 * time.Minute
	maxSessions = 1000
)

// sessions are in memory only: after a restart, everyone logs in again.
type sessions struct {
	mu   sync.Mutex
	list map[[32]byte]session // by a hash, so that nobody can read the cookies from memory dumps
}

type session struct {
	who     string
	expires time.Time
}

func (s *Server) secure() bool { return s.Login != nil && s.Login.address.Scheme == "https" }

func (s *Server) cookie(name, value string, age time.Duration) *http.Cookie {
	c := &http.Cookie{Name: "openfmr-" + name, Value: value, Path: "/", MaxAge: int(age.Seconds()), HttpOnly: true, Secure: s.secure(), SameSite: http.SameSiteLaxMode}
	if c.Secure {
		c.Name = "__Host-" + c.Name // browsers then refuse one that another host has set
	}
	if value == "" {
		c.MaxAge = -1
	}
	return c
}

func (s *Server) read(r *http.Request, name string) string {
	c, err := r.Cookie(s.cookie(name, "", 0).Name)
	if err != nil {
		return ""
	}
	return c.Value
}

// who returns the person who is logged in.
func (s *Server) who(r *http.Request) (string, bool) {
	key := sha256.Sum256([]byte(s.read(r, "session")))
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	one, ok := s.sessions.list[key]
	if ok && time.Now().After(one.expires) {
		delete(s.sessions.list, key)
		ok = false
	}
	return one.who, ok
}

func (s *Server) enter(w http.ResponseWriter, r *http.Request, who string) {
	value := rand.Text() + rand.Text()
	now := time.Now()
	s.sessions.mu.Lock()
	if s.sessions.list == nil {
		s.sessions.list = map[[32]byte]session{}
	}
	delete(s.sessions.list, sha256.Sum256([]byte(s.read(r, "session"))))
	for key, one := range s.sessions.list {
		if now.After(one.expires) || len(s.sessions.list) >= maxSessions {
			delete(s.sessions.list, key)
		}
	}
	s.sessions.list[sha256.Sum256([]byte(value))] = session{who, now.Add(sessionTime)}
	s.sessions.mu.Unlock()
	s.Log.Info("someone logged in", "who", who)
	http.SetCookie(w, s.cookie("session", value, sessionTime))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ string) {
	s.sessions.mu.Lock()
	delete(s.sessions.list, sha256.Sum256([]byte(s.read(r, "session"))))
	s.sessions.mu.Unlock()
	http.SetCookie(w, s.cookie("session", "", 0))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.who(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.show(w, 200, "login", page{Title: "Log in", Body: map[string]any{"Test": s.Login == nil}})
}

// Login is a login server that follows OpenID Connect, and who may enter.
type Login struct {
	issuer, client, secret string
	address                *url.URL // of this page
	admins                 []string
	http                   *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
}

// NewLogin describes the login. An admin is a sub, or an email address that the login server verified.
func NewLogin(issuer, client, secret string, address *url.URL, admins []string) (*Login, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !Local(u.Host)) {
		return nil, errors.New("the address of the login server must start with https://")
	}
	if client == "" {
		return nil, errors.New("the login server needs to know this program by a client id")
	}
	var list []string
	for _, a := range admins {
		if a = strings.TrimSpace(a); a != "" {
			list = append(list, a)
		}
	}
	if len(list) == 0 {
		return nil, errors.New("name who may enter; otherwise nobody can")
	}
	return &Login{issuer: issuer, client: client, secret: secret, address: address, admins: list, http: &http.Client{Timeout: 10 * time.Second}}, nil
}

// config asks the login server how to log in. The answer is kept if there was one.
func (l *Login) config(ctx context.Context) (*oauth2.Config, *oidc.Provider, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.provider == nil {
		// The provider keeps this context, to read new keys later.
		p, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), l.http), l.issuer)
		if err != nil {
			return nil, nil, err
		}
		l.provider = p
	}
	return &oauth2.Config{ClientID: l.client, ClientSecret: l.secret, Endpoint: l.provider.Endpoint(), RedirectURL: l.address.String() + "/login/done",
		Scopes: []string{oidc.ScopeOpenID, "email", "profile"}}, l.provider, nil
}

func (s *Server) startLogin(w http.ResponseWriter, r *http.Request) {
	c, _, err := s.Login.config(r.Context())
	if err != nil {
		s.Log.Error("the login server does not answer as it should", "error", err.Error())
		s.fail(w, "", http.StatusBadGateway, "The login server does not answer. Try again in a moment.")
		return
	}
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	http.SetCookie(w, s.cookie("login", state+"."+nonce+"."+verifier, loginTime))
	http.Redirect(w, r, c.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusSeeOther)
}

func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, text, why string) {
		s.Log.Warn("a login was refused", "why", why)
		s.fail(w, "", status, text)
	}
	const again = "The login did not work. Log in again."
	kept := strings.Split(s.read(r, "login"), ".")
	http.SetCookie(w, s.cookie("login", "", 0))
	q := r.URL.Query()
	if len(kept) != 3 || kept[0] == "" || subtle.ConstantTimeCompare([]byte(kept[0]), []byte(q.Get("state"))) != 1 {
		refuse(http.StatusBadRequest, again, "it was not started in this browser, or too long ago")
		return
	}
	if q.Get("code") == "" {
		refuse(http.StatusForbidden, "The login server did not let you in.", "the login server sent no code")
		return
	}
	c, provider, err := s.Login.config(r.Context())
	if err != nil {
		refuse(http.StatusBadGateway, again, "the login server does not answer")
		return
	}
	ctx := oidc.ClientContext(r.Context(), s.Login.http)
	token, err := c.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(kept[2]))
	if err != nil {
		why := "the login server refused the code" // not err, which has the answer of the login server
		var e *oauth2.RetrieveError
		if errors.As(err, &e) && e.ErrorCode != "" {
			why += ": " + e.ErrorCode
		}
		refuse(http.StatusBadGateway, again, why)
		return
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := provider.Verifier(&oidc.Config{ClientID: s.Login.client}).Verify(ctx, raw)
	if err != nil || id.Subject == "" || subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(kept[1])) != 1 {
		refuse(http.StatusForbidden, again, "the token is not valid")
		return
	}
	var claims struct {
		Email    string `json:"email"`
		Verified any    `json:"email_verified"` // some send it as a text
	}
	if err := id.Claims(&claims); err != nil {
		refuse(http.StatusForbidden, again, "the token is not valid")
		return
	}
	who := id.Subject
	verified := claims.Email != "" && (claims.Verified == true || claims.Verified == "true")
	if verified {
		who = claims.Email
	}
	if !slices.ContainsFunc(s.Login.admins, func(a string) bool { return a == id.Subject || verified && strings.EqualFold(a, claims.Email) }) {
		refuse(http.StatusForbidden, "You are logged in, but you are not one of the people who may use this page.", "not an administrator: sub "+id.Subject)
		return
	}
	s.enter(w, r, who)
}
