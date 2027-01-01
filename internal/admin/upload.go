package admin

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/source"
)

// MaxUpload is the largest file that can be sent. A complete SNOMED CT edition has about 1 GB.
var MaxUpload int64 = 8 << 30

const (
	uploadTime = 6 * time.Hour
	maxField   = 4000
)

// format is a kind of release, with what its form asks for.
type format struct {
	Name, Title, Give, Accept string
	Fields                    []field
}

type field struct {
	Name, Label, Help string
	Need              bool
	set               func(*source.Options, string) error
}

func simple(name, label, help string, need bool, to func(*source.Options) *string) field {
	return field{name, label, help, need, func(o *source.Options, v string) error { *to(o) = v; return nil }}
}

var (
	urlField      = simple("url", "Address of the code system", "Such as http://hl7.org/fhir/sid/icd-10", true, func(o *source.Options) *string { return &o.URL })
	versionField  = simple("version", "Version", "", true, func(o *source.Options) *string { return &o.Version })
	titleField    = simple("title", "Title", "For lists", false, func(o *source.Options) *string { return &o.Title })
	languageField = simple("language", "Language of the display names", "Such as en", false, func(o *source.Options) *string { return &o.Language })
)

var formats = []format{
	{"snomed", "SNOMED CT", "The zip of a complete edition in the format RF2, or of an extension together with what it builds on. With only a part of SNOMED CT, codes that are not in it are \"not known\"", ".zip", []field{
		languageField,
		{"maps", "Code systems of simple maps", "One in each line: the number of the reference set, =, and the address of the code system. You can leave this empty", false, func(o *source.Options, v string) error {
			for line := range strings.Lines(v) {
				if line = strings.TrimSpace(line); line == "" {
					continue
				}
				refset, address, ok := strings.Cut(line, "=")
				if !ok {
					return errors.New("each line for simple maps must have a number, =, and an address")
				}
				o.MapSystems[strings.TrimSpace(refset)] = strings.TrimSpace(address)
			}
			return nil
		}},
	}},
	{"loinc", "LOINC", "The zip of a release, or only Loinc.csv", ".zip,.csv", []field{versionField, languageField}},
	{"icd11", "ICD-11", "The zip or file SimpleTabulation-ICD-11-MMS-en", ".zip,.txt", nil},
	{"icd10", "ICD-10", "One XML file in the format ClaML, also in a zip", ".zip,.xml", []field{urlField,
		simple("version", "Version", "If the file does not say it", false, func(o *source.Options) *string { return &o.Version }), titleField}},
	{"fhir", "FHIR package", "A package (.tgz), a zip with JSON or XML files, or one such file", ".tgz,.gz,.zip,.json,.xml", nil},
	{"csv", "Table (CSV)", "A CSV file with the names of the columns in the first line", ".csv", []field{urlField, versionField, titleField, languageField,
		simple("code", "Column with the code", "", true, func(o *source.Options) *string { return &o.CSV.Code }),
		simple("display", "Column with the name", "", false, func(o *source.Options) *string { return &o.CSV.Display }),
		simple("parent", "Column with the code that is one step wider", "", false, func(o *source.Options) *string { return &o.CSV.Parent }),
		{"complete", "The table is complete.", "It has all codes, also retired ones. The server then says that all others are wrong.", false, func(o *source.Options, v string) error {
			if v != "yes" {
				return errors.New("a table is complete or not")
			}
			o.Complete = true
			return nil
		}},
	}},
}

func (s *Server) format(w http.ResponseWriter, r *http.Request, who string) (format, bool) {
	i := slices.IndexFunc(formats, func(f format) bool { return f.Name == r.PathValue("format") })
	if i < 0 {
		s.fail(w, who, http.StatusNotFound, "There is no such page.")
		return format{}, false
	}
	return formats[i], true
}

func (s *Server) chooseFormat(w http.ResponseWriter, _ *http.Request, who string) {
	s.show(w, 200, "choose", page{Title: "Load a release", Who: who})
}

func (s *Server) loadForm(w http.ResponseWriter, r *http.Request, who string) {
	if f, ok := s.format(w, r, who); ok {
		s.show(w, 200, "load", page{Title: "Load: " + f.Title, Who: who, Body: f})
	}
}

// upload saves the file and loads it in the background.
func (s *Server) upload(ctx context.Context, w http.ResponseWriter, r *http.Request, who string) {
	f, ok := s.format(w, r, who)
	if !ok {
		return
	}
	ctx, end, ok := s.begin(ctx)
	if !ok {
		s.fail(w, who, http.StatusConflict, "Another file is being loaded. Wait until it is done.")
		return
	}
	started := false
	defer func() {
		if !started {
			end("")
		}
	}()
	c := http.NewResponseController(w)
	_ = c.SetReadDeadline(time.Now().Add(uploadTime))
	_ = c.SetWriteDeadline(time.Now().Add(uploadTime + time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, MaxUpload)
	dir, err := os.MkdirTemp(s.UploadDir, "openfmr-terminology-")
	if err != nil {
		s.Log.Error("there is no folder for uploads", "error", err.Error())
		s.fail(w, who, http.StatusInternalServerError, "There is no folder where the file could be saved. The log says more.")
		return
	}
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	file, with, options, err := receive(r, f, dir)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = check(append([]string{file}, with...))
	}
	if err != nil {
		s.fail(w, who, http.StatusBadRequest, said(err))
		return
	}
	started = true
	s.Log.Info("a load was started", "format", f.Name, "by", who)
	go s.background(end, dir, func() error {
		return s.load(ctx, file, with, load.Options{Format: f.Name, File: filepath.Base(file), ConfirmedBy: who, Source: options})
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// check finds out whether files can be opened, while the person still looks at the form.
func check(names []string) error {
	for _, name := range names {
		set, err := archive.Open(name)
		if err != nil {
			return err
		}
		set.Close()
	}
	return nil
}

// background does a job, removes its folder and then lets others begin.
func (s *Server) background(end func(string), dir string, do func() error) {
	text := ""
	// First of all that is deferred, so that the folder is gone when someone sees the end.
	defer func() { end(text) }()
	defer os.RemoveAll(dir)
	defer func() {
		if recover() != nil {
			s.Log.Error("the program has a mistake", "route", "load")
			text = "The program has a mistake."
		}
	}()
	if err := do(); err != nil {
		text = said(err)
	}
}

// load loads a file, and returns an error only if that did not get as far as the list of loads.
func (s *Server) load(ctx context.Context, file string, with []string, o load.Options) error {
	set, err := archive.Open(file)
	if err != nil {
		return err
	}
	defer set.Close()
	for _, name := range with {
		one, err := archive.Open(name)
		if err != nil {
			return err
		}
		defer one.Close()
		o.Source.With = append(o.Source.With, one)
	}
	r, err := load.Run(ctx, s.DB, set, o)
	if err == nil {
		return nil
	}
	// The reason can name codes, so it is only on the page.
	s.Log.Warn("a load did not work", "load", r.Load)
	if r.Load == 0 {
		return err
	}
	return nil
}

// problem is a mistake that the person who sent the form can correct.
type problem string

func (p problem) Error() string { return string(p) }

func said(err error) string {
	var large *http.MaxBytesError
	var p problem
	switch {
	case errors.As(err, &large):
		return "The file is too large."
	case errors.As(err, &p):
		return string(p)
	case errors.Is(err, context.Canceled):
		return "The program is being stopped."
	}
	return "The file could not be loaded: " + err.Error()
}

// receive reads the form as it comes, because the files are too large for the memory. The files are last:
// first those that a release builds on, and then the release.
func receive(r *http.Request, f format, dir string) (file string, with []string, o source.Options, err error) {
	o.MapSystems = map[string]string{}
	form, err := r.MultipartReader()
	if err != nil {
		return "", nil, o, problem("The form was not sent as it should be.")
	}
	given := url.Values{}
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			return "", nil, o, problem("Choose a file.")
		}
		if err != nil {
			return "", nil, o, err
		}
		name := part.FormName()
		if name != "file" && name != "with" {
			b, err := io.ReadAll(io.LimitReader(part, maxField+1))
			if err != nil {
				return "", nil, o, err
			}
			if len(b) > maxField || !utf8.Valid(b) {
				return "", nil, o, problem("A field is too long.")
			}
			given.Add(name, strings.TrimSpace(string(b)))
			continue
		}
		if given.Get("rights") != "yes" {
			return "", nil, o, problem("Read the terms of the publisher, and confirm that you may use the file.")
		}
		if name == "with" {
			if part.FileName() == "" {
				continue // nothing was chosen
			}
			if f.Name != "snomed" || len(with) >= 9 {
				return "", nil, o, problem("These are too many files.")
			}
			path, err := save(part, filepath.Join(dir, strconv.Itoa(len(with))))
			if err != nil {
				return "", nil, o, err
			}
			with = append(with, path)
			continue
		}
		for _, one := range f.Fields {
			v := given.Get(one.Name)
			if v == "" {
				if one.Need {
					return "", nil, o, problem("This is needed: " + one.Label + ".")
				}
				continue
			}
			if err := one.set(&o, v); err != nil {
				return "", nil, o, problem("Please correct this: " + err.Error() + ".")
			}
		}
		file, err = save(part, filepath.Join(dir, "release"))
		return file, with, o, err
	}
}

// save saves one file in a folder of its own.
func save(part *multipart.Part, dir string) (string, error) {
	name := part.FileName()
	if name == "" {
		return "", problem("Choose a file.")
	}
	if len(name) > 200 || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.ContainsFunc(name, unicode.IsControl) || !utf8.ValidString(name) {
		return "", problem("Give the file a simpler name.")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", problem("Give the file a simpler name.")
	}
	n, err := io.Copy(out, part)
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil && n == 0 {
		err = problem("The file is empty.")
	}
	return path, err
}
