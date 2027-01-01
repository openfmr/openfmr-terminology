package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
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
	list, err := feed.Read(ctx, f.Arg(0), access())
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
	releases, err := list.Needed(e, len(with) > 0)
	if m := (feed.Missing{}); errors.As(err, &m) {
		return fmt.Errorf("%w. Get it from its publisher, and name the file with -with", err)
	}
	if err != nil {
		return err
	}
	folder, err := os.MkdirTemp("", "openfmr-terminology-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	for i, e := range releases {
		if i > 0 {
			fmt.Fprintf(out, "It builds on %s, which is downloaded too.\n", e.Version)
		}
		if !e.Checked() {
			fmt.Fprintf(out, "Note: the list has no checksum for the file of %s.\n", e.Version)
		}
	}
	last := ""
	names, err := list.DownloadAll(ctx, releases, folder, func(_ feed.Entry, done, total int64) {
		if line := "downloading" + percent(done, total); line != last {
			fmt.Fprintln(progress, line)
			last = line
		}
	})
	if err != nil {
		return err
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

func access() feed.Access {
	get := func(name string) string { return os.Getenv("OPENFMR_TERMINOLOGY_FEED_" + name) }
	return feed.Access{User: get("USER"), Password: get("PASSWORD"), TokenURL: get("TOKEN_URL")}
}

func showFeed(list *feed.Feed, loaded map[string]bool, all bool, out io.Writer) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "VERSION\tKIND\tREMARK\tTITLE")
	entries := list.Current()
	if all {
		entries = list.Entries
	}
	for _, e := range entries {
		about := e.Why
		switch {
		case loaded[e.Version]:
			about = "loaded"
		case about == "" && len(e.Needs) > 0:
			about = "builds on " + strings.Join(e.Needs, ", ")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Version, e.Kind, about, e.Title)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if left := len(list.Entries) - len(entries); left > 0 {
		fmt.Fprintf(out, "%d more are old or can't be loaded, or have the same content; -all lists them.\n", left)
	}
	return nil
}
