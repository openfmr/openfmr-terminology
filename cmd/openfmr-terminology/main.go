// Command openfmr-terminology loads code systems into PostgreSQL, and answers questions about them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/store"
)

const usage = `Usage: openfmr-terminology COMMAND

  migrate                     create the tables, or bring them up to date
  load FORMAT [options] FILE  load a release; FORMAT is snomed, loinc, icd11, icd10, csv or fhir
  feed URL                    list the releases that a publisher offers, or load one
  loads                       list the loads, and how far they are
  stop LOAD                   stop a load that is running
  list                        list the code systems that are loaded
  maps                        list the maps between code systems that are loaded
  show URL CODE               show a code in every loaded version
  remove LOAD                 remove everything that a load brought
  default URL [VERSION]       choose the version that answers when none is named
  closures                    list the tables that others keep with $closure
  forget NAME                 remove such a table, with its codes
  serve                       answer FHIR requests
  admin                       show the admin page, to do all this in a browser

OPENFMR_TERMINOLOGY_DATABASE_URL has the address of the database.
OPENFMR_TERMINOLOGY_READ_TOKEN has the token that serve asks for, if it is set.
OPENFMR_TERMINOLOGY_FEED_USER and …_FEED_PASSWORD are for feed, if the publisher needs them.
"openfmr-terminology load FORMAT -h" lists the options.
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
	case err != nil:
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, progress io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(out, usage)
		return nil
	}
	name, args := args[0], args[1:]
	need := map[string]int{"migrate": 0, "loads": 0, "list": 0, "maps": 0, "closures": 0, "forget": 1, "stop": 1, "remove": 1, "show": 2}
	n, known := need[name]
	switch {
	case name == "load":
		return loadCommand(ctx, args, out, progress)
	case name == "feed":
		return feedCommand(ctx, args, out, progress)
	case name == "serve":
		return serve(ctx, args, out, progress)
	case name == "admin":
		return adminCommand(ctx, args, out, progress)
	case name == "default":
		return setDefault(ctx, args, out)
	case !known:
		return fmt.Errorf("there is no command %q\n\n%s", name, usage)
	case len(args) != n:
		return fmt.Errorf("%q needs %d arguments\n\n%s", name, n, usage)
	}
	db, err := open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	switch name {
	case "migrate":
		done, err := database.Migrate(ctx, db)
		for _, d := range done {
			fmt.Fprintln(out, d)
		}
		if err == nil && len(done) == 0 {
			fmt.Fprintln(out, "Everything is up to date.")
		}
		return err
	case "loads":
		return loads(ctx, db, out)
	case "list":
		return list(ctx, db, out)
	case "maps":
		return maps(ctx, db, out)
	case "show":
		return show(ctx, db, out, args[0], args[1])
	case "closures":
		list, err := store.Closures(ctx, db)
		for _, c := range list {
			fmt.Fprintf(out, "%q has %d codes, last changed %s\n", c.Name, c.Codes, c.Changed.Format(time.DateOnly))
		}
		if err == nil && len(list) == 0 {
			fmt.Fprintln(out, "There are none.")
		}
		return err
	case "forget":
		ok, err := store.ForgetClosure(ctx, db, args[0])
		if err == nil && !ok {
			err = errors.New("there is no such table; the command closures lists them")
		}
		if err == nil {
			fmt.Fprintln(out, "Removed.")
		}
		return err
	}
	id, err := strconv.ParseInt(args[0], 10, 32)
	if err != nil {
		return errors.New("the load must be a number from the command loads")
	}
	do, said := load.Stop, "The load will stop in a moment."
	if name == "remove" {
		do, said = load.Remove, "Removed."
	}
	ok, err := do(ctx, db, int32(id))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("there is no such load to %s", name)
	}
	fmt.Fprintln(out, said)
	return nil
}

func open(ctx context.Context) (*pgxpool.Pool, error) {
	url := os.Getenv("OPENFMR_TERMINOLOGY_DATABASE_URL")
	if url == "" {
		return nil, errors.New("OPENFMR_TERMINOLOGY_DATABASE_URL is not set")
	}
	return database.Open(ctx, url)
}

type files []string

func (f *files) String() string     { return "" }
func (f *files) Set(s string) error { *f = append(*f, s); return nil }

type only map[string]string

func (o only) String() string { return "" }
func (o only) Set(s string) error {
	name, value, ok := strings.Cut(s, "=")
	if !ok {
		return errors.New("must be NAME=VALUE")
	}
	o[name] = value
	return nil
}

func loadCommand(ctx context.Context, args []string, out, progress io.Writer) error {
	if len(args) == 0 {
		return errors.New("name the format: snomed, loinc, icd11, icd10, csv or fhir")
	}
	format := args[0]
	if _, ok := source.Formats[format]; !ok && format != "-h" {
		return fmt.Errorf("the format %q is not known; use snomed, loinc, icd11, icd10, csv or fhir", format)
	}
	o := source.Options{MapSystems: map[string]string{}}
	var by, parents string
	o.CSV.Only, o.CSV.ParentsOnly = map[string]string{}, map[string]string{}
	f := flag.NewFlagSet("load "+format, flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&by, "rights-confirmed-by", "", "your name. With it you confirm that you may use this code system. Many need a licence")
	f.StringVar(&o.URL, "url", "", "address of the code system (icd10, csv)")
	f.StringVar(&o.Version, "version", "", "version, if the files don't say it")
	f.StringVar(&o.Title, "title", "", "title for lists")
	f.StringVar(&o.Language, "language", "", "language of the display names, such as en")
	f.StringVar(&o.CSV.Code, "code", "", "csv: column with the code")
	f.StringVar(&o.CSV.Display, "display", "", "csv: column with the display name")
	f.StringVar(&o.CSV.Parent, "parent", "", "csv: column with the code that is one step wider")
	f.Var(only(o.CSV.Only), "only", "csv: only lines with COLUMN=VALUE. Can be repeated")
	f.BoolVar(&o.Complete, "complete", false, "csv, and snomed for small made-up editions: the files have all codes, also retired ones, so others are wrong")
	f.StringVar(&parents, "parents-file", "", "csv: second file that says which code is wider")
	f.StringVar(&o.CSV.ParentsCode, "parents-code", "", "csv: its column with the code")
	f.StringVar(&o.CSV.ParentsUp, "parents-parent", "", "csv: its column with the wider code")
	f.Var(only(o.CSV.ParentsOnly), "parents-only", "csv: only its lines with COLUMN=VALUE. Can be repeated")
	f.Var(only(o.MapSystems), "map-system", "snomed: REFSET=ADDRESS says which code system a simple map is for, because the files don't. Can be repeated")
	var with files
	f.Var(&with, "with", "snomed: a release that this extension builds on, such as the international edition. Can be repeated")
	if err := f.Parse(args[min(1, len(args)):]); err != nil {
		return err
	}
	if format == "-h" {
		f.Usage()
		return nil
	}
	if f.NArg() != 1 {
		return errors.New("give one file or folder, after the options")
	}
	if strings.TrimSpace(by) == "" {
		return errors.New("many code systems need a licence. Read the terms of the publisher, and then confirm with -rights-confirmed-by \"Your name\" that you may use it. The name and time are saved")
	}
	if len(with) > 0 && format != "snomed" {
		return errors.New("-with is only for snomed")
	}
	for _, name := range with {
		set, err := archive.Open(name)
		if err != nil {
			return err
		}
		defer set.Close()
		o.With = append(o.With, set)
	}
	if parents != "" {
		var err error
		if o.CSV.Parents, err = archive.Open(parents); err != nil {
			return err
		}
		defer o.CSV.Parents.Close()
	}
	db, err := open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = loadFile(ctx, db, f.Arg(0), format, filepath.Base(f.Arg(0)), strings.TrimSpace(by), o, out, progress)
	return err
}

// loadFile loads a release. name is what the list of loads calls it.
func loadFile(ctx context.Context, db *pgxpool.Pool, file, format, name, by string, o source.Options, out, progress io.Writer) ([]load.Version, error) {
	set, err := archive.Open(file)
	if err != nil {
		return nil, err
	}
	defer set.Close()
	start, last := time.Now(), ""
	r, err := load.Run(ctx, db, set, load.Options{
		Format: format, File: name, ConfirmedBy: by, Source: o,
		Progress: func(p load.Progress) {
			line := fmt.Sprintf("load %d: %s%s", p.Load, p.Stage, percent(p.Done, p.Total))
			if p.Stage != "" && line != last {
				fmt.Fprintln(progress, line)
				last = line
			}
		},
	})
	if err != nil {
		return nil, err
	}
	for _, v := range r.Versions {
		fmt.Fprintf(out, "%s %s: %d codes\n", v.URL, v.Version, v.Concepts)
	}
	for _, n := range r.Notes {
		fmt.Fprintln(out, "Note:", n)
	}
	fmt.Fprintf(out, "Load %d is done after %s. %d pairs say what is under what.\n", r.Load, time.Since(start).Round(100*time.Millisecond), r.Pairs)
	return r.Versions, nil
}

func percent(done, total int64) string {
	if total <= 0 {
		return ""
	}
	return fmt.Sprintf(", %d%%", done*100/total)
}

func loads(ctx context.Context, db *pgxpool.Pool, out io.Writer) error {
	all, err := store.Loads(ctx, db)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "LOAD\tSTATE\tFORMAT\tFILE\tSTARTED\tRIGHTS CONFIRMED BY\t")
	for _, l := range all {
		about := l.Error
		if l.State == "running" {
			about = l.Stage + percent(l.Done, l.Total)
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", l.ID, l.State, l.Format, l.File, l.Started.Format("2006-01-02 15:04"), l.ConfirmedBy, about)
	}
	return w.Flush()
}

func list(ctx context.Context, db *pgxpool.Pool, out io.Writer) error {
	all, err := store.Versions(ctx, db)
	if err != nil {
		return err
	}
	chosen, err := store.Defaults(ctx, db)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "LOAD\tCODE SYSTEM\tVERSION\tCODES\tCONTENT\tTITLE")
	for _, v := range all {
		if d := chosen[v.URL]; d != "" && (d == v.Version || strings.HasPrefix(v.Version, d+"/version/")) {
			v.Title += " (chosen)"
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\t%s\n", v.LoadID, v.URL, v.Version, v.Concepts, v.Content, v.Title)
	}
	return w.Flush()
}

func maps(ctx context.Context, db *pgxpool.Pool, out io.Writer) error {
	all, err := store.Maps(ctx, db)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "LOAD\tMAP\tVERSION\tMATCHES\tFROM\tTO\t")
	for _, m := range all {
		fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\t%s\t%s\n", m.LoadID, m.URL, m.Version, m.Matches, m.From, m.To, m.Refused)
	}
	return w.Flush()
}

func show(ctx context.Context, db *pgxpool.Pool, out io.Writer, url, code string) error {
	found, err := store.Find(ctx, db, url, code)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return errors.New("no loaded version has this code")
	}
	for _, c := range found {
		var about []string
		for text, yes := range map[string]bool{"inactive": c.Inactive, "only groups others": c.Abstract && !c.Place, "a place in the hierarchy, not a code": c.Place} {
			if yes {
				about = append(about, text)
			}
		}
		fmt.Fprintf(out, "%s\n  %s", c.Version, c.Display)
		if len(about) > 0 {
			fmt.Fprintf(out, " (%s)", strings.Join(about, ", "))
		}
		fmt.Fprintf(out, "\n  %d parents, %d codes above, %d codes under it\n", c.Parents, c.Above, c.Below)
		for _, n := range c.Names {
			fmt.Fprintln(out, "  -", n)
		}
	}
	return nil
}
