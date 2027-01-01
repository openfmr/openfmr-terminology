package feed

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	head = `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom" xmlns:ncts="http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0" xmlns:sct="http://snomed.info/syndication/sct-extension/1.0.0"><title>Made up</title>`
	item = "http://example.org/item"
)

// entry makes an entry. more goes into the link, and inside into the entry.
func entry(version, kind, href, more, inside string) string {
	return fmt.Sprintf(`<entry><title>Release</title><link rel="related" href="/notes.pdf" length="1"/><link rel="alternate" href="%s" %s/><category term="%s"/>
		<published>2026-02-03T00:00:00Z</published><ncts:contentItemIdentifier>%s</ncts:contentItemIdentifier><ncts:contentItemVersion>%s</ncts:contentItemVersion>%s</entry>`, href, more, kind, item, version, inside)
}

// serve makes a publisher. What starts with < is a list, and all other answers are files.
func serve(t *testing.T, answers map[string]string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, a)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestRead(t *testing.T) {
	old := maxList
	maxList = 1 << 20
	defer func() { maxList = old }()
	v := func(date string) string { return item + "/version/" + date }
	s := serve(t, map[string]string{"/list": head +
		entry(v("20250101"), "SCT_RF2_SNAPSHOT", "a", "", "") +
		entry(v("20260101"), "SCT_RF2_ALL", "b", "", `<sct:packageDependency><sct:editionDependency>http://example.org/other</sct:editionDependency></sct:packageDependency>`) +
		entry(v("20260101"), "SCT_RF2_SNAPSHOT", "c", "", "") +
		entry(v("20260101"), "SCT_RF2_FULL", "d", "", "") +
		strings.ReplaceAll(entry("bundle-1", "FHIR_Bundle", "e", "", `<ncts:fhirVersion>4.0.1</ncts:fhirVersion>`), item, "http://example.org/bundle") +
		strings.ReplaceAll(entry("bundle-3", "FHIR_Bundle", "e", "", `<ncts:fhirVersion>3.0.1</ncts:fhirVersion>`), item, "http://example.org/three") +
		strings.ReplaceAll(entry("bundle-x", "FHIR_Bundle", "e", "", ""), item, "http://example.org/unsaid") +
		strings.ReplaceAll(entry("index", "BINARY", "e", "", ""), item, "http://example.org/binary") +
		strings.ReplaceAll(entry("", "SCT_RF2_ALL", "e", "", ""), item, "http://example.org/nameless") +
		strings.ReplaceAll(entry("two", "SCT_RF2_ALL", "e", "", `<link rel="alternate" href="f"/>`), item, "http://example.org/two") +
		strings.ReplaceAll(entry("day-a", "FHIR_Package", "e", "", `<ncts:fhirVersion>4.0.1</ncts:fhirVersion>`)+entry("day-b", "FHIR_Package", "e", "", `<ncts:fhirVersion>4.0.1</ncts:fhirVersion>`), item, "http://example.org/day") +
		`<entry><title>bad&#x202e;` + "\n" + `title</title></entry></feed>`,
		"/html": "<html><body>Log in</body></html>", "/cut": head + "<entry>", "/long": head + strings.Repeat(" ", int(maxList)) + "</feed>"})
	f, err := Read(t.Context(), s.URL+"/list", Access{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Title != "Made up" || len(f.Entries) != 13 {
		t.Errorf("%q %d", f.Title, len(f.Entries))
	}
	for _, e := range f.Entries {
		if strings.ContainsAny(e.Title, "\u202e\n") {
			t.Errorf("%q", e.Title)
		}
	}
	for _, c := range []struct{ what, href, err string }{
		{v("20250101"), "a", ""},
		{v("20260101"), "c", ""}, // the smallest of those that can be loaded
		{item, "c", ""},
		{"http://example.org/bundle", "e", ""},
		{"bundle-1", "e", ""},
		{"bundle-3", "", "R4"},
		{"bundle-x", "", "R4"},
		{"index", "", "this kind"},
		{"http://example.org/nameless", "", "which version"},
		{"two", "", "exactly one file"},
		{"http://example.org/day", "", "several versions"},
		{"day-b", "e", ""},
		{"nothing", "", "no such release"},
	} {
		e, err := f.Find(c.what)
		if e.href != c.href || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %q, %v", c.what, e.href, err)
		}
	}
	for _, e := range f.Entries {
		if e.href == "b" && !slices.Equal(e.Needs, []string{"http://example.org/other"}) || e.Version == "bundle-1" && e.Date != "20260203" {
			t.Errorf("%+v", e)
		}
	}
	for path, want := range map[string]string{"/html": "no list", "/cut": "no list", "/long": "too long", "/none": "404"} {
		if _, err := Read(t.Context(), s.URL+path, Access{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	for a, want := range map[string]string{"http://example.org/list": "https", "ftp://127.0.0.1/": "https", "file:///etc/hosts": "https", "https://me:secret@127.0.0.1/": "password in the address", "": "https", "http://localhost.example.org/": "https"} {
		if _, err := Read(t.Context(), a, Access{}); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", a, err)
		}
	}
}

func TestDownload(t *testing.T) {
	const zip, other = "PK\x03\x04 made up", "PK\x03\x04 made UP"
	s256, m5 := fmt.Sprintf("%x", sha256.Sum256([]byte(zip))), fmt.Sprintf("%X", md5.Sum([]byte(zip)))
	s := serve(t, map[string]string{"/zip": zip, "/other": other, "/html": "<html>", "/json": "\uFEFF {}", "/tgz": "\x1f\x8b", "/empty": ""})
	for _, c := range []struct{ href, more, want string }{
		{"zip", `ncts:sha256Hash="` + s256 + `"`, "release.zip"},
		{"zip", `sct:md5Hash="` + m5 + `"`, "release.zip"},
		{"zip", "", "release.zip"},
		{"zip", `length="12"`, "release.zip"},
		{"zip", `length="13"`, "length"},
		{"other", `ncts:sha256Hash="` + s256 + `"`, "checksum"},
		{"other", `sct:md5Hash="` + m5 + `"`, "checksum"},
		{"other", `sct:md5Hash="` + fmt.Sprintf("%x", md5.Sum([]byte(other))) + `" ncts:sha256Hash="` + s256 + `"`, "checksum"},
		{"html", "", "not a release"},
		{"empty", "", "not a release"},
		{"json", "", "release.json"},
		{"tgz", "", "release.tgz"},
		{"none", "", "404"},
		{"zip", `length="9000000000"`, "too large"},
		{"http://example.org/zip", "", "https"},
		{"file:///etc/hosts", "", "https"},
	} {
		list := serve(t, map[string]string{"/": head + entry("1", "SCT_RF2_ALL", strings.Replace(s.URL+"/"+c.href, s.URL+"/http", "http", 1), c.more, "") + "</feed>"})
		if strings.HasPrefix(c.href, "file:") {
			list = serve(t, map[string]string{"/": head + entry("1", "SCT_RF2_ALL", c.href, c.more, "") + "</feed>"})
		}
		f, err := Read(t.Context(), list.URL, Access{})
		if err != nil {
			t.Fatal(err)
		}
		e, err := f.Find("1")
		if err != nil {
			t.Fatal(err)
		}
		name, err := f.Download(t.Context(), e, t.TempDir(), nil)
		if err != nil {
			name = err.Error()
		}
		if !strings.Contains(name, c.want) {
			t.Errorf("%s %s: %s", c.href, c.more, name)
		}
		if err == nil {
			b, _ := os.ReadFile(name)
			if c.href == "zip" && string(b) != zip {
				t.Errorf("%q", b)
			}
		}
	}
	old := MaxFile
	MaxFile = 5
	defer func() { MaxFile = old }()
	list := serve(t, map[string]string{"/": head + entry("1", "SCT_RF2_ALL", s.URL+"/zip", "", "") + "</feed>"})
	f, _ := Read(t.Context(), list.URL, Access{})
	if _, err := f.Download(t.Context(), f.Entries[0], t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a file that is longer than it says: %v", err)
	}
}

// The password and the token must never reach anyone but the publisher.
func TestAccess(t *testing.T) {
	const zip = "PK\x03\x04"
	var strange []string // what others got
	stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		strange = append(strange, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, zip)
	}))
	defer stranger.Close()
	tokens := 0
	var own *httptest.Server
	own = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		in := user == "me" && password == "secret"
		switch r.URL.Path {
		case "/token":
			tokens++
			if r.FormValue("grant_type") != "client_credentials" || !in {
				http.Error(w, "you sent "+password, 400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"key","token_type":"bearer","expires_in":60}`)
			return
		case "/token-elsewhere":
			http.Redirect(w, r, stranger.URL, http.StatusTemporaryRedirect)
			return
		}
		if !in && r.Header.Get("Authorization") != "Bearer key" {
			http.Error(w, "no", 401)
			return
		}
		switch r.URL.Path {
		case "/list":
			_, _ = io.WriteString(w, head+entry("own", "SCT_RF2_ALL", "/zip", "", "")+entry("link", "SCT_RF2_ALL", stranger.URL, "", "")+
				entry("redirect", "SCT_RF2_ALL", "/away", "", "")+entry("unsafe", "SCT_RF2_ALL", "/unsafe", "", "")+entry("circle", "SCT_RF2_ALL", "/circle", "", "")+"</feed>")
		case "/away":
			http.Redirect(w, r, stranger.URL+"/?key=hidden", http.StatusFound)
		case "/unsafe":
			http.Redirect(w, r, "http://example.org/?key=hidden", http.StatusFound)
		case "/circle":
			http.Redirect(w, r, "/circle", http.StatusFound)
		default:
			_, _ = io.WriteString(w, zip)
		}
	}))
	defer own.Close()
	for _, a := range []Access{{User: "me", Password: "secret"}, {User: "me", Password: "secret", TokenURL: own.URL + "/token"}} {
		f, err := Read(t.Context(), own.URL+"/list", a)
		if err != nil {
			t.Fatal(err)
		}
		for what, good := range map[string]bool{"own": true, "link": true, "redirect": true, "unsafe": false, "circle": false} {
			e, err := f.Find(what)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.Download(t.Context(), e, t.TempDir(), nil)
			if (err == nil) != good || err != nil && (strings.Contains(err.Error(), "hidden") || what == "unsafe" && !strings.Contains(err.Error(), "https")) {
				t.Errorf("%s: %v", what, err)
			}
		}
	}
	if strings.Join(strange, "") != "" || len(strange) != 4 {
		t.Errorf("others got %q", strange)
	}
	if tokens != 1 {
		t.Errorf("%d tokens", tokens)
	}
	strange = nil
	for _, a := range []Access{{}, {User: "me", Password: "wrong-one"}, {User: "me", Password: "wrong-one", TokenURL: own.URL + "/token"}, {User: "me", Password: "secret", TokenURL: own.URL + "/token-elsewhere"}, {User: "me", Password: "secret", TokenURL: "http://example.org/"}} {
		if _, err := Read(t.Context(), own.URL+"/list", a); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "wrong-one") {
			t.Errorf("%+v: %v", a, err)
		}
	}
	if _, err := Read(t.Context(), own.URL+"/list", Access{User: "me", Password: "secret", TokenURL: "http://127.0.0.1:1/"}); err == nil || err.Error() != "the publisher gave no token" {
		t.Errorf("nobody answers at the token address: %v", err)
	}
	if len(strange) > 0 {
		t.Errorf("the password went to another address")
	}
}

func TestQuiet(t *testing.T) {
	old := Quiet
	Quiet = 300 * time.Millisecond
	defer func() { Quiet = old }()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list" {
			_, _ = io.WriteString(w, head+entry("slow", "SCT_RF2_ALL", "/slow", "", "")+entry("quiet", "SCT_RF2_ALL", "/quiet", "", "")+"</feed>")
			return
		}
		_, _ = io.WriteString(w, "PK\x03\x04"+strings.Repeat("x", 1000))
		for range 8 { // slow, but never quiet for too long
			w.(http.Flusher).Flush()
			if r.URL.Path == "/quiet" {
				<-r.Context().Done()
				return
			}
			time.Sleep(100 * time.Millisecond)
			_, _ = io.WriteString(w, "x")
		}
	}))
	defer s.Close()
	f, err := Read(t.Context(), s.URL+"/list", Access{})
	if err != nil {
		t.Fatal(err)
	}
	slow, _ := f.Find("slow")
	if _, err := f.Download(t.Context(), slow, t.TempDir(), nil); err != nil {
		t.Error(err)
	}
	quiet, _ := f.Find("quiet")
	if _, err := f.Download(t.Context(), quiet, t.TempDir(), nil); !errors.Is(err, errQuiet) {
		t.Error(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := f.Download(ctx, quiet, t.TempDir(), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
}
