package admin

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/feed"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/store"
)

// offer is a release in the publisher's list.
type offer struct {
	feed.Entry
	Loaded bool
}

// releases reads the publisher's list. Its address is an option of the program and never comes from the
// browser, because the program could reach what the person can't.
func (s *Server) releases(w http.ResponseWriter, r *http.Request, who string) (*feed.Feed, map[string]bool, bool) {
	if s.Feed == "" {
		s.fail(w, who, http.StatusNotFound, "No publisher's list was set up. The option is admin -feed.")
		return nil, nil, false
	}
	loaded, err := store.Loaded(r.Context(), s.DB)
	if err != nil {
		s.broken(w, r, who, err)
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	list, err := feed.Read(ctx, s.Feed, s.Access)
	if err != nil {
		s.Log.Warn("the publisher's list could not be read", "error", err.Error())
		s.fail(w, who, http.StatusBadGateway, "The publisher's list could not be read: "+err.Error()+".")
		return nil, nil, false
	}
	return list, loaded, true
}

func (s *Server) offers(w http.ResponseWriter, r *http.Request, who string) {
	list, loaded, ok := s.releases(w, r, who)
	if !ok {
		return
	}
	all := r.URL.Query().Get("all") == "yes"
	entries := list.Current()
	if all {
		entries = list.Entries
	}
	var offers []offer
	for _, e := range entries {
		offers = append(offers, offer{e, loaded[e.Version]})
	}
	s.show(w, 200, "feed", page{Title: "Releases from the publisher", Who: who, Body: map[string]any{"Title": list.Title, "Offers": offers, "All": all, "More": len(list.Entries) - len(entries)}})
}

// find finds the release that the person chose, and what it builds on.
func (s *Server) find(w http.ResponseWriter, r *http.Request, who, version string) (*feed.Feed, []feed.Entry, bool) {
	list, loaded, ok := s.releases(w, r, who)
	if !ok {
		return nil, nil, false
	}
	e, err := list.Find(version)
	if err != nil {
		s.fail(w, who, http.StatusConflict, "This can't be loaded: "+err.Error()+".")
		return nil, nil, false
	}
	if loaded[e.Version] {
		s.fail(w, who, http.StatusConflict, "This release is loaded already.")
		return nil, nil, false
	}
	needed, err := list.Needed(e, false)
	if err != nil {
		s.fail(w, who, http.StatusConflict, "This can't be loaded: "+err.Error()+". Get both files from the publishers, and load them under \"Load\".")
		return nil, nil, false
	}
	return list, needed, true
}

func (s *Server) confirmOffer(w http.ResponseWriter, r *http.Request, who string) {
	if _, needed, ok := s.find(w, r, who, r.URL.Query().Get("version")); ok {
		s.show(w, 200, "offer", page{Title: "Load this release?", Who: who, Body: needed})
	}
}

// loadOffer downloads and loads a release in the background.
func (s *Server) loadOffer(ctx context.Context, w http.ResponseWriter, r *http.Request, who string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if r.PostFormValue("rights") != "yes" {
		s.fail(w, who, http.StatusBadRequest, "Read the terms of the publisher, and confirm that you may use the release.")
		return
	}
	list, needed, ok := s.find(w, r, who, r.PostFormValue("version"))
	if !ok {
		return
	}
	ctx, end, ok := s.begin(ctx)
	if !ok {
		s.fail(w, who, http.StatusConflict, "Another file is being loaded. Wait until it is done.")
		return
	}
	dir, err := os.MkdirTemp(s.UploadDir, "openfmr-terminology-")
	if err != nil {
		end("")
		s.Log.Error("there is no folder for uploads", "error", err.Error())
		s.fail(w, who, http.StatusInternalServerError, "There is no folder where the file could be saved. The log says more.")
		return
	}
	s.job.tell("Downloading "+needed[0].Version, 0, 0)
	s.Log.Info("a download was started", "version", needed[0].Version, "by", who)
	go s.background(end, dir, func() error {
		names, err := list.DownloadAll(ctx, needed, dir, func(e feed.Entry, done, total int64) { s.job.tell("Downloading "+e.Version, done, total) })
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return problem("The download was stopped.")
			}
			return problem("The download did not work: " + err.Error() + ".")
		}
		s.job.tell("", 0, 0)
		return s.load(ctx, names[0], names[1:], load.Options{Format: needed[0].Format, File: needed[0].Version, ConfirmedBy: who, Source: source.Options{}})
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) stopDownload(w http.ResponseWriter, r *http.Request, who string) {
	s.job.mu.Lock()
	running := strings.HasPrefix(s.job.stage, "Downloading")
	if running {
		s.job.cancel()
	}
	s.job.mu.Unlock()
	if !running {
		s.fail(w, who, http.StatusConflict, "Nothing is being downloaded any more.")
		return
	}
	s.Log.Info("a download was asked to stop", "by", who)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
