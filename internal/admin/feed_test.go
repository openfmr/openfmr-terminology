package admin

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/feed"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/store"
)

const sct = "http://snomed.info/sct/900000000000207008"

// releases makes an edition and an extension of it, as zips.
func releases(t *testing.T) (edition, extension []byte) {
	t.Helper()
	a, b := t.TempDir(), t.TempDir()
	if err := (sample.SNOMED{Concepts: 200, Date: "20260101"}).Write(a); err != nil {
		t.Fatal(err)
	}
	if err := (sample.Extension{Date: "20260301", Needs: "20260101"}).Write(a, b); err != nil {
		t.Fatal(err)
	}
	zipped := func(dir string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		if err := z.AddFS(os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		_ = z.Close()
		return b.Bytes()
	}
	return zipped(a), zipped(b)
}

func loaded(w *world) (list []string) {
	w.t.Helper()
	all, err := store.Versions(w.t.Context(), w.s.DB)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, v := range all {
		list = append(list, v.Version)
	}
	return
}

func TestFeed(t *testing.T) {
	t.Parallel()
	w := start(t, nil)
	edition, extension := releases(t)
	nation := "http://snomed.info/sct/" + sample.Module
	list := `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:ncts="http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0" xmlns:sct="http://snomed.info/syndication/sct-extension/1.0.0"><title>Made up</title>`
	add := func(title, item, date, kind, file string, sum []byte, needs string) {
		hash := ""
		if sum != nil {
			hash = fmt.Sprintf(`ncts:sha256Hash="%x"`, sha256.Sum256(sum))
		}
		list += fmt.Sprintf(`<entry><title>%s</title><rights>Made-up &lt;i&gt;terms&lt;/i&gt;</rights><link rel="alternate" href="%s" length="%d" %s/><category term="%s"/><ncts:contentItemIdentifier>%s</ncts:contentItemIdentifier><ncts:contentItemVersion>%s/version/%s</ncts:contentItemVersion>
			<sct:packageDependency><sct:editionDependency>%s</sct:editionDependency></sct:packageDependency></entry>`, title, file, max(len(sum), 5_000_000), hash, kind, item, item, date, needs)
	}
	add("Edition &lt;b&gt;one&lt;/b&gt;", sct, "20260101", "SCT_RF2_SNAPSHOT", "/edition", edition, "")
	add("Old edition", sct, "20250101", "SCT_RF2_SNAPSHOT", "/edition", edition, "")
	add("Nation", nation, "20260301", "SCT_RF2_ALL", "/extension", extension, sct+"/version/20260101")
	add("Lost", nation+"1", "20260301", "SCT_RF2_ALL", "/extension", extension, sct+"/version/20200101")
	add("Wrong", nation+"2", "20260301", "SCT_RF2_ALL", "/extension", edition, "")
	add("Slow", nation+"3", "20260301", "SCT_RF2_ALL", "/slow", nil, "")
	add("Index", nation+"4", "20260301", "BINARY", "/index", nil, "")
	list += "</feed>"
	slow := make(chan struct{}, 1)
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != "me" || password != "secretword" {
			http.Error(w, "no", 401)
			return
		}
		switch r.URL.Path {
		case "/list":
			_, _ = io.WriteString(w, list)
		case "/edition":
			_, _ = w.Write(edition)
		case "/extension":
			_, _ = w.Write(extension)
		case "/slow":
			_, _ = w.Write(append([]byte("PK\x03\x04"), make([]byte, 2_000_000)...))
			w.(http.Flusher).Flush()
			slow <- struct{}{}
			<-r.Context().Done()
		}
	}))
	t.Cleanup(p.Close)

	for _, path := range []string{"/feed", "/feed/release?version=x"} {
		s, b := w.get(path)
		w.has(s, b, 200, "Log in for testing")
	}
	for _, path := range []string{"/feed/release", "/feed/stop"} {
		s, b := w.post(path)
		w.has(s, b, 401)
	}
	w.post("/login/test")
	s, b := w.get("/feed")
	w.has(s, b, 404, "-feed")
	if strings.Contains(b, `href="/feed"`) {
		t.Error("the page leads to a list that is not there")
	}
	w.s.Feed = p.URL + "/list"
	s, b = w.get("/feed")
	w.has(s, b, 502, "refuses access")
	w.s.Access = feed.Access{User: "me", Password: "secretword"}

	// Another address from the browser changes nothing.
	s, b = w.get("/feed?url=" + url.QueryEscape("http://127.0.0.1:1/"))
	w.has(s, b, 200, "Made up", "Edition &lt;b&gt;one&lt;/b&gt;", "Builds on", "5.0\u00a0MB", "2 more are", sct+"/version/20260101", `href="/feed/release?version=`)
	if strings.Contains(b, "Old edition") || strings.Contains(b, "<b>one") || strings.Contains(b, "BINARY") {
		t.Errorf("%s", b)
	}
	s, b = w.get("/feed?all=yes")
	w.has(s, b, 200, "Old edition", "Can't be loaded: this server can&#39;t read this kind", "Show only the newest")

	ask := func(version string) (int, string) { return w.get("/feed/release?version=" + url.QueryEscape(version)) }
	s, b = ask(nation + "/version/20260301")
	w.has(s, b, 200, "one edition", "Nation", "Edition &lt;b&gt;one", "Made-up &lt;i&gt;terms", "Test login", `value="`+nation+`/version/20260301"`)
	s, b = ask(nation + "3/version/20260301")
	w.has(s, b, 200, "no checksum")
	s, b = ask(nation + "1/version/20260301")
	w.has(s, b, 409, "builds on "+sct+"/version/20200101")
	s, b = ask("nothing")
	w.has(s, b, 409, "no such release")

	get := func(version string, more ...string) (int, string) {
		return w.post("/feed/release", append([]string{"version", version}, more...)...)
	}
	s, b = get(nation + "/version/20260301")
	w.has(s, b, 400, "confirm that you may")
	if n := len(loaded(w)); n != 0 {
		t.Fatalf("%d are loaded", n)
	}
	s, b = get(nation+"/version/20260301", "rights", "yes")
	w.has(s, b, 200)
	w.s.Wait()
	w.empty()
	if l := loaded(w); len(l) != 1 || l[0] != nation+"/version/20260301" {
		t.Errorf("loaded: %v", l)
	}
	if all, err := store.Loads(t.Context(), w.s.DB); err != nil || len(all) != 1 || all[0].ConfirmedBy != "Test login" || all[0].File != nation+"/version/20260301" {
		t.Errorf("%+v %v", all, err)
	}
	s, b = w.get("/feed")
	w.has(s, b, 200, ">loaded</b>")
	s, b = get(nation+"/version/20260301", "rights", "yes")
	w.has(s, b, 409, "loaded already")

	// A file that is not the one in the list.
	s, b = get(nation+"2/version/20260301", "rights", "yes")
	w.has(s, b, 200)
	w.s.Wait()
	w.empty()
	s, b = w.get("/")
	w.has(s, b, 200, "the checksum is different")

	// Nothing else can start during a download, and it can be stopped.
	s, b = w.post("/feed/stop")
	w.has(s, b, 409, "Nothing is being downloaded")
	s, b = get(nation+"3/version/20260301", "rights", "yes")
	w.has(s, b, 200)
	<-slow
	for end := time.Now().Add(10 * time.Second); ; {
		if s, b = w.get("/"); strings.Contains(b, "40%") || time.Now().After(end) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	w.has(s, b, 200, "Downloading "+nation+"3/version/20260301, 40%", `http-equiv="refresh"`, `action="/feed/stop"`)
	s, b = get(sct+"/version/20260101", "rights", "yes")
	w.has(s, b, 409, "Another file is being loaded")
	s, b = w.send("csv", "x.csv", table, animals("1")...)
	w.has(s, b, 409, "Another file is being loaded")
	s, b = w.post("/feed/stop")
	w.has(s, b, 200)
	w.s.Wait()
	w.empty()
	s, b = w.get("/")
	w.has(s, b, 200, "The download was stopped")
	if text := w.logs.String(); strings.Contains(text, "secretword") || strings.Contains(text, "ERROR") || !strings.Contains(text, "a download was started") {
		t.Errorf("the log: %s", text)
	}

	// Stopping the program stops a download too.
	s, b = get(nation+"3/version/20260301", "rights", "yes")
	w.has(s, b, 200)
	<-slow
	w.stop()
	w.s.Wait()
	w.empty()
}

// An extension is sent together with what it builds on.
func TestExtension(t *testing.T) {
	t.Parallel()
	w := start(t, nil)
	w.post("/login/test")
	edition, extension := releases(t)
	s, b := w.get("/load/snomed")
	w.has(s, b, 200, `name="with"`, "multiple")
	s, b = w.get("/load/fhir")
	if w.has(s, b, 200); strings.Contains(b, `name="with"`) {
		t.Error("only SNOMED CT has extensions")
	}
	send := func(format string, rights bool, files ...any) (int, string) {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		if rights {
			_ = m.WriteField("rights", "yes")
		}
		for i := 0; i < len(files); i += 3 {
			f, _ := m.CreateFormFile(files[i].(string), files[i+1].(string))
			_, _ = f.Write(files[i+2].([]byte))
		}
		_ = m.Close()
		r, _ := http.NewRequest("POST", w.url+"/load/"+format, &b)
		r.Header.Set("Content-Type", m.FormDataContentType())
		return w.do(r)
	}
	s, b = send("snomed", false, "with", "a.zip", edition, "file", "a.zip", extension)
	w.has(s, b, 400, "confirm that you may")
	s, b = send("fhir", true, "with", "a.zip", edition, "file", "a.zip", extension)
	w.has(s, b, 400, "too many files")
	s, b = send("snomed", true, "with", "a.zip", []byte("no zip"), "file", "a.zip", extension)
	w.has(s, b, 400, "zip file is damaged")
	s, b = send("snomed", true, "with", "a.zip", edition)
	w.has(s, b, 400, "Choose a file")
	many := []any{}
	for range 10 {
		many = append(many, "with", "a.zip", edition)
	}
	s, b = send("snomed", true, append(many, "file", "a.zip", extension)...)
	w.has(s, b, 400, "too many files")
	w.empty()
	s, b = send("snomed", true, "with", "", []byte{}, "file", "a.zip", extension)
	w.has(s, b, 200)
	w.s.Wait()
	s, b = w.get("/")
	w.has(s, b, 200, "failed: ", "international edition")
	s, b = send("snomed", true, "with", "a.zip", edition, "file", "a.zip", extension) // both files may have the same name
	w.has(s, b, 200)
	w.s.Wait()
	w.empty()
	if l := loaded(w); len(l) != 1 || l[0] != "http://snomed.info/sct/"+sample.Module+"/version/20260301" {
		t.Errorf("loaded: %v", l)
	}
}
