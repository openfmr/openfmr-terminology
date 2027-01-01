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
	if e.Needs != "" {
		fmt.Fprintf(out, "Note: this release builds on %s. It can only be loaded if it has that content too.\n", e.Needs)
	}
	if !e.Checked() {
		fmt.Fprintln(out, "Note: the list has no checksum for this file.")
	}
	folder, err := os.MkdirTemp("", "openfmr-terminology-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	last := ""
	file, err := list.Download(ctx, e, folder, func(done, total int64) {
		if line := "downloading" + percent(done, total); line != last {
			fmt.Fprintln(progress, line)
			last = line
		}
	})
	if err != nil {
		return err
	}
	versions, err := loadFile(ctx, db, file, e.Format, e.Version, strings.TrimSpace(*by), source.Options{}, out, progress)
	if err != nil {
		return err
	}
	if e.Format == "snomed" && len(versions) == 1 && versions[0].Version != e.Version {
		fmt.Fprintf(out, "Note: the list calls this %s, but its files say %s.\n", e.Version, versions[0].Version)
	}
	return nil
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
		case about == "" && e.Needs != "":
			about = "builds on " + e.Needs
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
