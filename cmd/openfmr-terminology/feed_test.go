package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

// A publisher offers releases, and the command finds, loads and remembers them.
func TestFeed(t *testing.T) {
	_, address := testdb.New(t)
	t.Setenv("OPENFMR_TERMINOLOGY_DATABASE_URL", address)
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	dir := t.TempDir()
	if err := (sample.SNOMED{Concepts: 300, Date: "20260101"}).Write(dir); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	if err := z.AddFS(os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	const sct, bundle = "http://snomed.info/sct/900000000000207008", "http://example.org/fhir/Bundle/colours"
	files := map[string][]byte{"/snomed": b.Bytes(), "/broken": []byte("PK\x03\x04"),
		"/bundle": []byte(`{"resourceType":"Bundle","type":"batch","entry":[{"resource":{"resourceType":"CodeSystem","url":"http://example.org/colours","version":"1","status":"active","content":"complete","concept":[{"code":"red"}]}},
			{"fullUrl":"urn:uuid:1"},{"resource":{"resourceType":"Organization"}},{"resource":{"resourceType":"ValueSet","url":"http://example.org/all-colours","status":"active","compose":{"include":[{"system":"http://example.org/colours"}]}}}]}`)}
	list := `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:ncts="http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0"><title>Made up</title>`
	add := func(item, version, kind, file string) {
		sum := sha256.Sum256(files[file])
		list += fmt.Sprintf(`<entry><title>Made up %s</title><link rel="alternate" href="%s" ncts:sha256Hash="%x"/><category term="%s"/><published>2026-01-01T00:00:00Z</published>
			<ncts:contentItemIdentifier>%s</ncts:contentItemIdentifier><ncts:contentItemVersion>%s</ncts:contentItemVersion><ncts:fhirVersion>4.0.1</ncts:fhirVersion></entry>`, file, file, sum, kind, item, version)
	}
	add(sct, sct+"/version/20250101", "SCT_RF2_SNAPSHOT", "/broken")
	add(sct, sct+"/version/20260101", "SCT_RF2_SNAPSHOT", "/snomed")
	add(bundle, bundle+"/1", "FHIR_Bundle", "/bundle")
	add("http://example.org/index", "http://example.org/index/1", "BINARY", "/index")
	downloads := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list" {
			_, _ = w.Write([]byte(list + "</feed>"))
			return
		}
		downloads++
		_, _ = w.Write(files[r.URL.Path])
	}))
	defer s.Close()
	command := func(args ...string) (string, error) {
		var out, progress bytes.Buffer
		err := run(t.Context(), args, &out, &progress)
		return out.String(), err
	}
	want := func(has, hasNot string, args ...string) {
		t.Helper()
		out, err := command(args...)
		if err != nil || !strings.Contains(out, has) || hasNot != "" && strings.Contains(out, hasNot) {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	want("20260101", "20250101", "feed", s.URL+"/list")
	want("2 more are old", "BINARY", "feed", s.URL+"/list")
	want("can't read this kind", "more are old", "feed", "-all", s.URL+"/list")
	if _, err := command("feed", "-load", sct, s.URL+"/list"); err == nil || !strings.Contains(err.Error(), "licence") || downloads > 0 {
		t.Errorf("nobody confirmed the rights: %v", err)
	}
	if _, err := command("feed", "-load", sct+"/version/20250101", "-rights-confirmed-by", "Tester", s.URL+"/list"); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a broken file: %v", err)
	}
	want("is done after", "", "feed", "-load", sct, "-rights-confirmed-by", "Tester", s.URL+"/list")
	want("is done after", "", "feed", "-load", bundle, "-rights-confirmed-by", "Tester", s.URL+"/list")
	before := downloads
	want("is loaded already", "", "feed", "-load", sct, "-rights-confirmed-by", "Tester", s.URL+"/list")
	want("is loaded already", "", "feed", "-load", bundle, "-rights-confirmed-by", "Tester", s.URL+"/list")
	if downloads != before {
		t.Error("it downloaded what is loaded already")
	}
	want("loaded", "", "feed", s.URL+"/list")
	want("http://example.org/colours", "", "list")
	want(sct+"/version/20260101", "", "list")
	want("Tester", "", "loads")
	if left, err := os.ReadDir(temp); err != nil || len(left) > 0 {
		t.Errorf("files are left: %v %v", left, err)
	}
}
