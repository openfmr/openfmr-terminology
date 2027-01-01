package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/feed"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/store"
)

func feedCommand(ctx context.Context, args []string, out, progress io.Writer) error {
	f := flag.NewFlagSet("feed", flag.ContinueOnError)
	f.SetOutput(out)
	all := f.Bool("all", false, "list also old releases, and those that can't be loaded")
	what := f.String("load", "", "download and load this version, or the newest version of this item, unless it is loaded")
	by := f.String("rights-confirmed-by", "", "your name. With it you confirm that you may use this release. Many need a licence")
	var with files
	f.Var(&with, "with", "a release that this one builds on, if the list doesn't have it. Can be repeated")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("give the address of one list, after the options")
	}
	if *what != "" && strings.TrimSpace(*by) == "" {
		return errors.New("many code systems need a licence. Read the terms of the publisher, and then confirm with -rights-confirmed-by \"Your name\" that you may use it. The name and time are saved")
	}
	db, err := open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	loaded, err := store.Loaded(ctx, db)
	if err != nil {
		return err
	}
	list, err := feed.Read(ctx, f.Arg(0), feed.Access{User: os.Getenv("OPENFMR_TERMINOLOGY_FEED_USER"), Password: os.Getenv("OPENFMR_TERMINOLOGY_FEED_PASSWORD"), TokenURL: os.Getenv("OPENFMR_TERMINOLOGY_FEED_TOKEN_URL")})
	if err != nil {
		return err
	}
	if *what == "" {
		return showFeed(list, loaded, *all, out)
	}
	e, err := list.Find(*what)
	if err != nil {
		return err
	}
	if loaded[e.Version] {
		fmt.Fprintf(out, "%s is loaded already.\n", e.Version)
		return nil
	}
	releases, err := needed(list, e, len(with) > 0)
	if err != nil {
		return err
	}
	folder, err := os.MkdirTemp("", "openfmr-terminology-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	var names []string
	last := ""
	for i, e := range releases {
		if i > 0 {
			fmt.Fprintf(out, "It builds on %s, which is downloaded too.\n", e.Version)
		}
		if !e.Checked() {
			fmt.Fprintf(out, "Note: the list has no checksum for the file of %s.\n", e.Version)
		}
		own := filepath.Join(folder, strconv.Itoa(i))
		if err := os.Mkdir(own, 0o700); err != nil {
			return err
		}
		name, err := list.Download(ctx, e, own, func(done, total int64) {
			if line := "downloading" + percent(done, total); line != last {
				fmt.Fprintln(progress, line)
				last = line
			}
		})
		if err != nil {
			return err
		}
		names = append(names, name)
	}
	var o source.Options
	for _, name := range append(names[1:], with...) {
		set, err := archive.Open(name)
		if err != nil {
			return err
		}
		defer set.Close()
		o.With = append(o.With, set)
	}
	versions, err := loadFile(ctx, db, names[0], e.Format, e.Version, strings.TrimSpace(*by), o, out, progress)
	if err != nil {
		return err
	}
	if e.Format == "snomed" && len(versions) == 1 && versions[0].Version != e.Version {
		fmt.Fprintf(out, "Note: the list calls this %s, but its files say %s.\n", e.Version, versions[0].Version)
	}
	return nil
}

// needed returns a release and all that it builds on. others says that files are there for what is missing;
// loading checks whether they fit.
func needed(list *feed.Feed, e feed.Entry, others bool) ([]feed.Entry, error) {
	all, seen := []feed.Entry{e}, map[string]bool{e.Version: true}
	for i := 0; i < len(all); i++ {
		for _, version := range all[i].Needs {
			if seen[version] {
				continue
			}
			seen[version] = true
			n, err := list.Find(version)
			if err != nil {
				if others {
					continue
				}
				return nil, fmt.Errorf("this release builds on %s, which can't be loaded from this list. Get it from its publisher, and name the file with -with", version)
			}
			all = append(all, n)
		}
	}
	return all, nil
}

func showFeed(list *feed.Feed, loaded map[string]bool, all bool, out io.Writer) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "VERSION\tKIND\tREMARK\tTITLE")
	shown, newest := map[string]bool{}, map[string]string{}
	for _, e := range list.Entries {
		about := e.Why
		switch {
		case loaded[e.Version]:
			about = "loaded"
		case about == "" && len(e.Needs) > 0:
			about = "builds on " + strings.Join(e.Needs, ", ")
		}
		if !all {
			if e.Format == "" || shown[e.Version] || newest[e.Item] > e.Date {
				continue
			}
			shown[e.Version], newest[e.Item] = true, e.Date
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Version, e.Kind, about, e.Title)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if left := len(list.Entries) - len(shown); !all && left > 0 {
		fmt.Fprintf(out, "%d more are old or can't be loaded, or have the same content; -all lists them.\n", left)
	}
	return nil
}
