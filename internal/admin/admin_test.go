package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/store"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

type logs struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logs) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type world struct {
	t      *testing.T
	s      *Server
	url    string
	client *http.Client
	logs   *logs
	stop   context.CancelFunc
}

func browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func start(t *testing.T, login func(address *url.URL) *Login) *world {
	t.Helper()
	db, address := testdb.New(t)
	read, err := database.OpenToRead(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Close)
	l := &logs{}
	s := &Server{DB: db, Read: read, Log: slog.New(slog.NewJSONHandler(l, nil)), UploadDir: t.TempDir()}
	h := httptest.NewUnstartedServer(nil)
	u, _ := url.Parse("http://" + h.Listener.Addr().String())
	if login != nil {
		s.Login = login(u)
	}
	ctx, stop := context.WithCancel(t.Context())
	h.Config.Handler = s.Handler(ctx)
	h.Start()
	t.Cleanup(func() { stop(); h.Close(); s.Wait() })
	return &world{t, s, h.URL, browser(), l, stop}
}

func (w *world) do(r *http.Request) (int, string) {
	w.t.Helper()
	a, err := w.client.Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer a.Body.Close()
	b, _ := io.ReadAll(a.Body)
	return a.StatusCode, string(b)
}

func (w *world) get(path string) (int, string) {
	w.t.Helper()
	r, _ := http.NewRequest("GET", w.url+path, nil)
	return w.do(r)
}

func (w *world) post(path string, pairs ...string) (int, string) {
	w.t.Helper()
	v := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	r, _ := http.NewRequest("POST", w.url+path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return w.do(r)
}

func (w *world) send(format, name, text string, pairs ...string) (int, string) {
	w.t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for i := 0; i < len(pairs); i += 2 {
		_ = m.WriteField(pairs[i], pairs[i+1])
	}
	f, _ := m.CreateFormFile("file", name)
	_, _ = io.WriteString(f, text)
	_ = m.Close()
	r, _ := http.NewRequest("POST", w.url+"/load/"+format, &b)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return w.do(r)
}

func (w *world) has(status int, body string, wantStatus int, want ...string) {
	w.t.Helper()
	if status != wantStatus {
		w.t.Errorf("status %d, not %d: %s", status, wantStatus, body)
	}
	for _, x := range want {
		if !strings.Contains(body, x) {
			w.t.Errorf("%q is not on the page: %s", x, body)
		}
	}
}

// empty checks that no upload was left behind.
func (w *world) empty() {
	w.t.Helper()
	if list, _ := os.ReadDir(w.s.UploadDir); len(list) > 0 {
		w.t.Errorf("%d uploads were left", len(list))
	}
}

const table = "code,text,up\nA1,Made-up <b>secretword</b> fever,\nA2,Made-up cough,A1\n"

func animals(version string) []string {
	return []string{"rights", "yes", "url", "http://example.org/a", "version", version, "title", "Made-up <i>list</i>", "code", "code", "display", "text", "parent", "up", "complete", "yes"}
}

func TestPages(t *testing.T) {
	t.Parallel()
	w := start(t, nil)
	// Nothing without a login.
	for _, p := range []string{"/", "/load", "/load/csv", "/search", "/remove/1"} {
		s, b := w.get(p)
		w.has(s, b, 200, "Log in for testing")
	}
	for _, p := range []string{"/default", "/remove/1", "/stop/1", "/search", "/load/csv", "/logout"} {
		s, b := w.post(p)
		w.has(s, b, 401)
	}
	s, b := w.post("/login/test")
	w.has(s, b, 200, "Nothing is loaded yet", "Test login")
	for _, f := range formats {
		s, b := w.get("/load/" + f.Name)
		w.has(s, b, 200, f.Title, `name="rights"`)
	}
	s, b = w.get("/load/none")
	w.has(s, b, 404)
	s, b = w.get("/none")
	w.has(s, b, 404)

	// Forms that are not right.
	for want, x := range map[string][]string{
		"confirm that you may":  {"x.csv", table, "url", "http://example.org/a"},
		"This is needed: Versi": {"x.csv", table, "rights", "yes", "url", "http://example.org/a"},
		"complete or not":       {"x.csv", table, "rights", "yes", "url", "http://example.org/a", "version", "1", "code", "code", "complete", "maybe"},
		"The file is empty":     append([]string{"x.csv", ""}, animals("1")...),
		"the zip file is damag": append([]string{"x.zip", "no zip"}, animals("1")...),
	} {
		s, b := w.send("csv", x[0], x[1], x[2:]...)
		w.has(s, b, 400, want)
		w.empty()
	}

	for _, v := range []string{"1", "2"} {
		s, b = w.send("csv", "made-up.csv", table, animals(v)...)
		w.has(s, b, 200)
		w.s.Wait()
	}
	w.empty()
	s, b = w.get("/")
	w.has(s, b, 200, "made-up.csv", "Made-up &lt;i&gt;list&lt;/i&gt;", "done", "Test login", `href="/remove/1"`)
	if strings.Contains(b, "<i>") || strings.Contains(b, `http-equiv="refresh"`) {
		t.Error("the page has foreign HTML, or loads itself again without a reason")
	}
	// The same version again is refused, and the list says why.
	s, b = w.send("csv", "again.csv", table, animals("2")...)
	w.has(s, b, 200)
	w.s.Wait()
	s, b = w.get("/")
	w.has(s, b, 200, "failed: ", "again.csv", "Nothing was changed")

	// The version that answers.
	s, b = w.post("/default", "url", "http://example.org/a", "version", "1")
	w.has(s, b, 200, "answers</b>", "selected>1<")
	s, b = w.post("/default", "url", "http://example.org/a", "version", "3")
	w.has(s, b, 409, "not loaded any more")
	s, b = w.post("/default", "url", "http://example.org/a", "version", "")
	w.has(s, b, 200)
	if d, _ := store.Defaults(t.Context(), w.s.DB); len(d) != 0 {
		t.Errorf("still chosen: %v", d)
	}

	// Searching.
	all, err := store.Versions(t.Context(), w.s.DB)
	if err != nil || len(all) != 2 {
		t.Fatalf("%v %v", all, err)
	}
	id := fmt.Sprint(all[0].ID)
	s, b = w.post("/search", "version", id, "text", "secr fev")
	w.has(s, b, 200, "A1", "1 found", "&lt;b&gt;secretword")
	s, b = w.post("/search", "version", id, "text", "zebra")
	w.has(s, b, 200, "Nothing found")
	s, b = w.post("/search", "version", "999", "text", "fever")
	w.has(s, b, 200, "choose a version that is loaded")
	s, b = w.get("/search?text=secretword")
	w.has(s, b, 200)
	if strings.Contains(b, "secretword") || strings.Contains(w.logs.String(), "secr") {
		t.Error("the search text was taken from the address, or is in the log")
	}

	// A release with other names, sent as a zip, and an edition that answers.
	dir := t.TempDir()
	if err := (sample.SNOMED{Concepts: 100, Date: "20260101"}).Write(dir); err != nil {
		t.Fatal(err)
	}
	var zipped bytes.Buffer
	z := zip.NewWriter(&zipped)
	if err := z.AddFS(os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	_ = z.Close()
	s, b = w.send("snomed", "sct.zip", zipped.String(), "rights", "yes", "maps", "1 = http://example.org/x")
	w.has(s, b, 200)
	w.s.Wait()
	s, b = w.get("/")
	w.has(s, b, 200, "Load 4 of sct.zip failed") // it has no such map
	s, b = w.send("snomed", "sct.zip", zipped.String(), "rights", "yes", "maps", "")
	w.has(s, b, 200)
	w.s.Wait()
	const edition = "http://snomed.info/sct/900000000000207008"
	s, b = w.post("/default", "url", "http://snomed.info/sct", "version", edition)
	w.has(s, b, 200, "answers</b>", `value="`+edition+`" selected`)
	all, _ = store.Versions(t.Context(), w.s.DB)
	s, b = w.post("/search", "version", fmt.Sprint(all[len(all)-1].ID), "text", sample.ID(48, "10"))
	w.has(s, b, 200, "not all codes") // it is too small to be a complete edition
	if _, err := w.s.DB.Exec(t.Context(), "UPDATE version SET content = 'complete'"); err != nil {
		t.Fatal(err)
	}
	s, b = w.post("/search", "version", fmt.Sprint(all[len(all)-1].ID), "text", sample.ID(48, "10"))
	w.has(s, b, 200, "1 found", sample.ID(48, "10"), "<small>es</small>")
	if text := w.logs.String(); strings.Contains(text, "ERROR") || strings.Contains(text, sample.ID(48, "10")) {
		t.Errorf("the log: %s", text)
	}
	w.empty()

	// Removing asks first.
	s, b = w.get("/remove/1")
	w.has(s, b, 200, "http://example.org/a 1", "2 codes", "Remove load 1")
	if all, _ := store.Versions(t.Context(), w.s.DB); len(all) != 3 {
		t.Error("looking at the page removed it")
	}
	s, b = w.post("/remove/1")
	w.has(s, b, 200)
	if all, _ := store.Versions(t.Context(), w.s.DB); len(all) != 2 {
		t.Error("not removed")
	}
	s, b = w.post("/remove/1")
	w.has(s, b, 409)
	s, b = w.get("/remove/x")
	w.has(s, b, 404)
	s, b = w.post("/stop/2")
	w.has(s, b, 409, "not running")

	s, b = w.post("/logout")
	w.has(s, b, 200, "Log in for testing")
	s, b = w.get("/search")
	w.has(s, b, 200, "Log in for testing")
}

func TestForeignWebsites(t *testing.T) {
	t.Parallel()
	w := start(t, nil)
	w.post("/login/test")
	for name, change := range map[string]func(*http.Request){
		"another website":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"another origin":      func(r *http.Request) { r.Header.Set("Origin", "http://example.org") },
		"another host":        func(r *http.Request) { r.Host = "example.org" },
		"through a proxy":     func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.1") },
		"a name like a local": func(r *http.Request) { r.Host = "127.0.0.1.example.org" },
	} {
		for _, p := range []string{"/login/test", "/default", "/remove/1"} {
			r, _ := http.NewRequest("POST", w.url+p, nil)
			change(r)
			if s, b := w.do(r); s != 403 && s != 421 {
				t.Errorf("%s, %s: %d %s", name, p, s, b)
			}
		}
	}
	a, err := w.client.Get(w.url)
	if err != nil {
		t.Fatal(err)
	}
	a.Body.Close()
	if p := a.Header.Get("Content-Security-Policy"); !strings.Contains(p, "default-src 'none'") || !strings.Contains(p, "frame-ancestors 'none'") || a.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", a.Header)
	}
}

// TestStop stops the program while a file arrives, and a second file while the first is busy.
func TestStop(t *testing.T) {
	t.Parallel()
	w := start(t, nil)
	w.post("/login/test")
	in, out := io.Pipe()
	m := multipart.NewWriter(out)
	r, _ := http.NewRequest("POST", w.url+"/load/csv", in)
	r.Header.Set("Content-Type", m.FormDataContentType())
	type answer struct {
		status int
		body   string
	}
	done := make(chan answer, 1)
	go func() { s, b := w.do(r); done <- answer{s, b} }()
	p := animals("1")
	for i := 0; i < len(p); i += 2 {
		_ = m.WriteField(p[i], p[i+1])
	}
	f, _ := m.CreateFormFile("file", "x.csv")
	_, _ = io.WriteString(f, table)
	s, b := w.send("csv", "y.csv", table, animals("2")...)
	w.has(s, b, 409, "Another file is being loaded")
	s, b = w.get("/")
	w.has(s, b, 200, "A file is arriving", `http-equiv="refresh"`)
	w.stop()
	_ = m.Close()
	_ = out.Close()
	a := <-done
	w.has(a.status, a.body, 400, "being stopped")
	w.s.Wait()
	w.empty()
	if all, _ := store.Loads(t.Context(), w.s.DB); len(all) != 0 {
		t.Errorf("loaded: %v", all)
	}
}

// loginServer is a made-up login server.
type loginServer struct {
	*httptest.Server
	key    *rsa.PrivateKey
	claims map[string]any // replaces the usual ones
	nonce  string
	proof  string
	wrong  bool // signs with another key
}

func newLoginServer(t *testing.T) *loginServer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	l := &loginServer{key: key}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": l.URL, "authorization_endpoint": l.URL + "/auth", "token_endpoint": l.URL + "/token", "jwks_uri": l.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "1", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		l.nonce, l.proof = q.Get("nonce"), q.Get("code_challenge")
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=secretcode&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		hash := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		id, secret, _ := r.BasicAuth()
		if r.PostFormValue("code") != "secretcode" || b64(hash[:]) != l.proof || id != "page" || secret != "secretsecret" {
			w.WriteHeader(400)
			reply(w, map[string]any{"error": "invalid_grant"})
			return
		}
		claims := map[string]any{"iss": l.URL, "aud": "page", "sub": "person-1", "nonce": l.nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()}
		for k, v := range l.claims {
			claims[k] = v
		}
		b, _ := json.Marshal(claims)
		text := b64([]byte(`{"alg":"RS256","kid":"1"}`)) + "." + b64(b)
		sum := sha256.Sum256([]byte(text))
		k := key
		if l.wrong {
			k, _ = rsa.GenerateKey(rand.Reader, 2048)
		}
		sign, _ := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
		reply(w, map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": text + "." + b64(sign)})
	})
	l.Server = httptest.NewServer(mux)
	t.Cleanup(l.Close)
	return l
}

func TestLogin(t *testing.T) {
	t.Parallel()
	l := newLoginServer(t)
	w := start(t, func(address *url.URL) *Login {
		login, err := NewLogin(l.URL, "page", "secretsecret", address, []string{"person-1", " chief@example.org "})
		if err != nil {
			t.Fatal(err)
		}
		return login
	})
	s, b := w.post("/login/test")
	w.has(s, b, 404)
	for _, x := range []struct {
		name   string
		claims map[string]any
		wrong  bool
		status int
		want   string
	}{
		{"by sub", nil, false, 200, "person-1"},
		{"by address", map[string]any{"sub": "2", "email": "Chief@example.org", "email_verified": true}, false, 200, "Chief@example.org"},
		{"address not verified", map[string]any{"sub": "2", "email": "chief@example.org"}, false, 403, "not one of the people"},
		{"address said to be wrong", map[string]any{"sub": "2", "email": "chief@example.org", "email_verified": "false"}, false, 403, "not one of the people"},
		{"address that is a sub", map[string]any{"sub": "2", "email": "person-1"}, false, 403, "not one of the people"},
		{"someone else", map[string]any{"sub": "3"}, false, 403, "not one of the people"},
		{"for another program", map[string]any{"aud": "other"}, false, 403, "did not work"},
		{"from another server", map[string]any{"iss": "http://example.org"}, false, 403, "did not work"},
		{"too old", map[string]any{"exp": 1}, false, 403, "did not work"},
		{"another login", map[string]any{"nonce": "other"}, false, 403, "did not work"},
		{"wrong signature", nil, true, 403, "did not work"},
	} {
		w.client = browser()
		l.claims, l.wrong = x.claims, x.wrong
		s, b := w.get("/login/start")
		if s != x.status || !strings.Contains(b, x.want) {
			t.Errorf("%s: %d %s", x.name, s, b)
		}
		s, b = w.get("/")
		if in := !strings.Contains(b, `href="/login/start"`); s != 200 || in != (x.status == 200) {
			t.Errorf("%s: logged in is %v", x.name, in)
		}
	}
	l.claims, l.wrong = nil, false
	// An answer that this browser did not ask for.
	w.client = browser()
	s, b = w.get("/login/done?code=secretcode&state=x")
	w.has(s, b, 400)
	s, b = w.get("/login/done?code=secretcode&state=")
	w.has(s, b, 400)
	if text := w.logs.String(); strings.Contains(text, "secret") {
		t.Errorf("a secret is in the log: %s", text)
	}
	// Sessions end.
	w.get("/login/start")
	w.s.sessions.mu.Lock()
	for k, one := range w.s.sessions.list {
		one.expires = time.Now().Add(-time.Second)
		w.s.sessions.list[k] = one
	}
	w.s.sessions.mu.Unlock()
	s, b = w.post("/default")
	w.has(s, b, 401)
}

func TestAddresses(t *testing.T) {
	t.Parallel()
	for text, good := range map[string]bool{"https://a.example.org": true, "https://a.example.org/": true, "http://127.0.0.1:8180": true, "http://a.example.org": false,
		"https://a.example.org/x": false, "https://u:p@a.example.org": false, "a.example.org": false, "": false, "https://a.example.org?x=1": false} {
		if _, err := ParseAddress(text); (err == nil) != good {
			t.Errorf("%q: %v", text, err)
		}
	}
	u, _ := url.Parse("https://a.example.org")
	for _, x := range [][3]string{{"http://login.example.org", "a", "b"}, {"https://login.example.org", "", "b"}, {"https://login.example.org", "a", " "}} {
		if _, err := NewLogin(x[0], x[1], "", u, []string{x[2]}); err == nil {
			t.Errorf("%q was taken", x)
		}
	}
	s := &Server{Login: &Login{address: u}}
	if c := s.cookie("session", "x", time.Hour); c.Name != "__Host-openfmr-session" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie: %+v", c)
	}
}
