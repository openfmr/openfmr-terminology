// Package feed reads a publisher's list of releases, and downloads one. The lists are in the Atom
// Syndication Format, which SNOMED International and several national centres use.
package feed

import (
	"bufio"
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

var (
	// MaxFile is the largest file that is downloaded.
	MaxFile int64 = 8 << 30
	// Quiet is how long a publisher may send nothing.
	Quiet = time.Minute

	maxList int64 = 50 << 20
)

// Access is what the publisher needs to let someone in. All of it can be empty.
type Access struct {
	User, Password string
	// TokenURL is where User and Password are exchanged for a token (OAuth 2, client credentials).
	TokenURL string
}

// Entry is one release in a list.
type Entry struct {
	Title, Item, Version, Kind string
	Date                       string   // such as 20260131
	Needs                      []string // the versions of other releases that this one builds on
	Format                     string   // for loading, or ""
	Why                        string   // why it can't be loaded
	Rights                     string   // what the publisher says about them
	Size                       int64    // of the file, as the list says

	href string
	sum  string
	hash func() hash.Hash
}

// Checked reports whether the list has a checksum for the file.
func (e Entry) Checked() bool { return e.hash != nil }

// Feed is a list of releases.
type Feed struct {
	Title   string
	Entries []Entry

	address *url.URL
	access  Access
	http    *http.Client
	header  string
}

type atom struct {
	XMLName xml.Name `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string   `xml:"http://www.w3.org/2005/Atom title"`
	Entry   []struct {
		Title     string `xml:"http://www.w3.org/2005/Atom title"`
		Published string `xml:"http://www.w3.org/2005/Atom published"`
		Rights    string `xml:"http://www.w3.org/2005/Atom rights"`
		Link      []struct {
			Rel    string `xml:"rel,attr"`
			Href   string `xml:"href,attr"`
			Length int64  `xml:"length,attr"`
			SHA256 string `xml:"http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0 sha256Hash,attr"`
			MD5    string `xml:"http://snomed.info/syndication/sct-extension/1.0.0 md5Hash,attr"`
		} `xml:"http://www.w3.org/2005/Atom link"`
		Category []struct {
			Term string `xml:"term,attr"`
		} `xml:"http://www.w3.org/2005/Atom category"`
		Item    string   `xml:"http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0 contentItemIdentifier"`
		Version string   `xml:"http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0 contentItemVersion"`
		FHIR    []string `xml:"http://ns.electronichealth.net.au/ncts/syndication/asf/extensions/1.0.0 fhirVersion"`
		Needs   []string `xml:"http://snomed.info/syndication/sct-extension/1.0.0 packageDependency>editionDependency"`
	} `xml:"http://www.w3.org/2005/Atom entry"`
}

// safe refuses addresses where others could read or change what is sent.
func safe(u *url.URL) error {
	local := u.Hostname() == "localhost"
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		local = ip.IsLoopback()
	}
	if u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return errors.New("the address must start with https://")
	}
	return nil
}

func same(a, b *url.URL) bool { return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host) }

// Read gets a list.
func Read(ctx context.Context, address string, a Access) (*Feed, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("the address of the list is not valid")
	}
	if u.User != nil {
		return nil, errors.New("don't put a password in the address, where others can see it")
	}
	if err := safe(u); err != nil {
		return nil, err
	}
	f := &Feed{address: u, access: a}
	f.http = &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 20 * time.Second, ResponseHeaderTimeout: Quiet, ForceAttemptHTTP2: true},
		CheckRedirect: func(r *http.Request, before []*http.Request) error {
			if len(before) >= 10 {
				return errors.New("the publisher sends this on too often")
			}
			if !same(r.URL, u) {
				r.Header.Del("Authorization")
			}
			return safe(r.URL)
		},
	}
	body, err := f.get(ctx, u)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	left := &io.LimitedReader{R: body, N: maxList + 1}
	var in atom
	err = xml.NewDecoder(left).Decode(&in)
	if left.N <= 0 {
		return nil, errors.New("the list is too long")
	}
	if err != nil {
		return nil, errors.New("this address has no list of releases in the Atom format")
	}
	f.Title = line(in.Title)
	for _, x := range in.Entry {
		e := Entry{Title: line(x.Title), Item: line(x.Item), Version: line(x.Version), Rights: line(x.Rights)}
		if len(x.Category) > 0 {
			e.Kind = line(x.Category[0].Term)
		}
		for _, n := range x.Needs {
			if n = line(n); n != "" {
				e.Needs = append(e.Needs, n)
			}
		}
		if m := dated.FindStringSubmatch(e.Version); m != nil {
			e.Date = m[1]
		} else if t, err := time.Parse("2006-01-02", x.Published[:min(10, len(x.Published))]); err == nil {
			e.Date = t.Format("20060102")
		}
		files := 0
		for _, l := range x.Link {
			if l.Rel != "alternate" && l.Rel != "" {
				continue
			}
			files++
			e.href, e.Size = l.Href, l.Length
			switch {
			case l.SHA256 != "":
				e.sum, e.hash = l.SHA256, sha256.New
			case l.MD5 != "":
				e.sum, e.hash = l.MD5, md5.New // finds damaged files. HTTPS keeps others from changing them
			default:
				e.hash = nil
			}
		}
		e.Format, e.Why = format(e.Kind, x.FHIR)
		switch {
		case e.Version == "":
			e.Format, e.Why = "", "the list doesn't say which version it is"
		case files != 1:
			e.Format, e.Why = "", "the list doesn't name exactly one file for it"
		}
		f.Entries = append(f.Entries, e)
	}
	slices.SortStableFunc(f.Entries, func(a, b Entry) int {
		return cmp.Or(strings.Compare(a.Item, b.Item), strings.Compare(b.Date, a.Date), strings.Compare(a.Kind, b.Kind))
	})
	return f, nil
}

var dated = regexp.MustCompile(`/version/([0-9]{8})$`)

// line makes a text from someone else safe to print.
func line(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return ' '
		}
		return r
	}, s)), " ")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500]) + "…"
	}
	return s
}

func format(kind string, fhir []string) (format, why string) {
	switch kind {
	case "SCT_RF2_SNAPSHOT", "SCT_RF2_ALL":
		return "snomed", ""
	case "SCT_RF2_FULL", "SCT_RF2_DELTA":
		return "", "it has no Snapshot files"
	case "FHIR_Package", "FHIR_Bundle", "FHIR_CodeSystem", "FHIR_ValueSet", "FHIR_ConceptMap":
		if slices.ContainsFunc(fhir, func(v string) bool { v = line(v); return v == "4" || strings.HasPrefix(v, "4.0") }) {
			return "fhir", ""
		}
		return "", "the list doesn't say that it is for FHIR R4"
	}
	return "", "this server can't read this kind"
}

// Find returns the release with this version, or the newest one of an item.
func (f *Feed) Find(what string) (Entry, error) {
	var found []Entry
	for _, e := range f.Entries {
		if e.Version == what || e.Item == what {
			found = append(found, e)
		}
	}
	if len(found) == 0 {
		return Entry{}, errors.New("the list has no such release")
	}
	newest := slices.MaxFunc(found, func(a, b Entry) int { return strings.Compare(a.Date, b.Date) }).Date
	found = slices.DeleteFunc(found, func(e Entry) bool { return e.Date != newest })
	for _, e := range found {
		if e.Version != found[0].Version {
			return Entry{}, errors.New("the list has several versions of this from the same day; name one version")
		}
	}
	// A Snapshot is smaller than a file that has everything.
	slices.SortStableFunc(found, func(a, b Entry) int {
		rank := func(e Entry) int {
			switch {
			case e.Format == "":
				return 2
			case e.Kind == "SCT_RF2_ALL":
				return 1
			}
			return 0
		}
		return rank(a) - rank(b)
	})
	if found[0].Format == "" {
		return Entry{}, fmt.Errorf("this release can't be loaded: %s", found[0].Why)
	}
	return found[0], nil
}

// Download saves the file of a release in a folder, checks it, and returns its name.
func (f *Feed) Download(ctx context.Context, e Entry, folder string, progress func(done, total int64)) (string, error) {
	u, err := f.address.Parse(e.href)
	if err != nil {
		return "", errors.New("the address of the file is not valid")
	}
	if err := safe(u); err != nil {
		return "", err
	}
	if e.Size > MaxFile {
		return "", errors.New("the file is too large")
	}
	body, err := f.get(ctx, u)
	if err != nil {
		return "", err
	}
	defer body.Close()
	in := bufio.NewReader(body)
	start, _ := in.Peek(512)
	var kind string
	switch {
	case strings.HasPrefix(string(start), "PK\x03\x04"):
		kind = ".zip"
	case strings.HasPrefix(string(start), "\x1f\x8b"):
		kind = ".tgz"
	case strings.HasPrefix(strings.TrimLeft(strings.TrimPrefix(string(start), "\uFEFF"), " \t\r\n"), "{"):
		kind = ".json"
	default:
		return "", errors.New("the publisher sent something that is not a release; maybe it wants a login, or a licence that is missing")
	}
	out, err := os.OpenFile(filepath.Join(folder, "release"+kind), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()
	to := io.Writer(out)
	var sum hash.Hash
	if e.hash != nil {
		sum = e.hash()
		to = io.MultiWriter(out, sum)
	}
	if progress != nil {
		to = io.MultiWriter(to, &count{total: e.Size, tell: progress})
	}
	n, err := io.Copy(to, io.LimitReader(in, MaxFile+1))
	switch {
	case err != nil:
		return "", clean(ctx, err)
	case n > MaxFile:
		return "", errors.New("the file is too large")
	case sum != nil && !strings.EqualFold(hex.EncodeToString(sum.Sum(nil)), strings.TrimSpace(e.sum)):
		return "", errors.New("the file is not the one in the list: the checksum is different")
	case sum == nil && e.Size > 0 && n != e.Size:
		return "", errors.New("the file is not the one in the list: the length is different")
	}
	return out.Name(), out.Close()
}

type count struct {
	done, total int64
	tell        func(done, total int64)
}

func (c *count) Write(b []byte) (int, error) {
	c.done += int64(len(b))
	c.tell(c.done, c.total)
	return len(b), nil
}

// get asks for an address. The user and password, or the token, only go to where the list is from.
func (f *Feed) get(ctx context.Context, u *url.URL) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	r, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		cancel(nil)
		return nil, errors.New("the address is not valid")
	}
	r.Header.Set("User-Agent", "openfmr-terminology")
	if same(u, f.address) {
		if err := f.login(ctx, r); err != nil {
			cancel(nil)
			return nil, err
		}
	}
	a, err := f.http.Do(r)
	if err != nil {
		err = clean(ctx, err)
		cancel(nil)
		return nil, err
	}
	if a.StatusCode != 200 {
		a.Body.Close()
		cancel(nil)
		switch a.StatusCode {
		case 401, 403:
			return nil, fmt.Errorf("the publisher refuses access (HTTP %d); you may need an account there and a licence", a.StatusCode)
		}
		return nil, fmt.Errorf("the publisher answered with HTTP %d", a.StatusCode)
	}
	return &patient{ctx, a.Body, time.AfterFunc(Quiet, func() { cancel(errQuiet) }), cancel}, nil
}

var errQuiet = errors.New("the publisher stopped sending")

// patient gives up if nothing comes for a while.
type patient struct {
	ctx    context.Context
	body   io.ReadCloser
	timer  *time.Timer
	cancel context.CancelCauseFunc
}

func (p *patient) Read(b []byte) (int, error) {
	n, err := p.body.Read(b)
	if err != nil && err != io.EOF {
		return n, clean(p.ctx, err)
	}
	p.timer.Reset(Quiet)
	return n, err
}

func (p *patient) Close() error {
	p.timer.Stop()
	p.cancel(nil)
	return p.body.Close()
}

// clean removes the address from an error, because it can have a key.
func clean(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	var e *url.Error
	for errors.As(err, &e) {
		err = e.Err
	}
	return err
}

func (f *Feed) login(ctx context.Context, r *http.Request) error {
	switch {
	case f.access.User == "":
		return nil
	case f.access.TokenURL == "":
		r.SetBasicAuth(f.access.User, f.access.Password)
		return nil
	}
	if f.header == "" {
		u, err := url.Parse(f.access.TokenURL)
		if err != nil || u.User != nil || safe(u) != nil {
			return errors.New("the address for the token must start with https://")
		}
		// Nothing here may be sent on to another address.
		client := &http.Client{Transport: f.http.Transport, Timeout: Quiet, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		c := clientcredentials.Config{ClientID: f.access.User, ClientSecret: f.access.Password, TokenURL: f.access.TokenURL}
		t, err := c.Token(context.WithValue(ctx, oauth2.HTTPClient, client))
		if err != nil {
			var e *oauth2.RetrieveError
			if errors.As(err, &e) && e.Response != nil { // not its text, which can have what was sent
				return fmt.Errorf("the publisher gave no token (HTTP %d)", e.Response.StatusCode)
			}
			return errors.New("the publisher gave no token")
		}
		f.header = t.Type() + " " + t.AccessToken
	}
	r.Header.Set("Authorization", f.header)
	return nil
}
