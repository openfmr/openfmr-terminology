package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/admin"
	"github.com/openfmr/openfmr-terminology/internal/database"
)

// adminCommand runs the page in the browser.
func adminCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("admin", flag.ContinueOnError)
	f.SetOutput(out)
	listen := f.String("listen", "127.0.0.1:8180", "address and port")
	test := f.Bool("test-login", false, "let everyone on this computer in, without a login server")
	uploads := f.String("upload-dir", "", "folder where files wait until they are loaded; the folder for temporary files if empty")
	list := f.String("feed", "", "address of a publisher's list of releases, to load from it on the page")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return errors.New("admin has only options")
	}
	s := &admin.Server{Log: slog.New(slog.NewJSONHandler(logs, nil)), UploadDir: *uploads, Feed: *list, Access: access()}
	get := func(name string) string { return os.Getenv("OPENFMR_TERMINOLOGY_ADMIN_" + name) }
	issuer := get("ISSUER")
	switch {
	case *test && issuer != "":
		return errors.New("choose either -test-login or OPENFMR_TERMINOLOGY_ADMIN_ISSUER")
	case *test:
		if !admin.Local(*listen) {
			return errors.New("the test login works only on this computer, so -listen must be such as 127.0.0.1:8180")
		}
	case issuer == "":
		return errors.New("set OPENFMR_TERMINOLOGY_ADMIN_ISSUER to the address of your login server, or try the page with -test-login")
	default:
		address, err := admin.ParseAddress(get("URL"))
		if err != nil {
			return fmt.Errorf("OPENFMR_TERMINOLOGY_ADMIN_URL: %w", err)
		}
		if s.Login, err = admin.NewLogin(issuer, get("CLIENT_ID"), get("CLIENT_SECRET"), address, strings.Split(get("USERS"), ",")); err != nil {
			return err
		}
	}
	db, err := open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if ok, err := database.Current(ctx, db); err != nil {
		return err
	} else if !ok {
		return errors.New("the tables are not up to date; run migrate first")
	}
	read, err := database.OpenToRead(ctx, os.Getenv("OPENFMR_TERMINOLOGY_DATABASE_URL"))
	if err != nil {
		return err
	}
	defer read.Close()
	s.DB, s.Read = db, read
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	h := &http.Server{Handler: s.Handler(ctx), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		ErrorLog: slog.NewLogLogger(slog.DiscardHandler, 0)}
	fmt.Fprintf(out, "The admin page is at http://%s\n", listener.Addr())
	done := make(chan error, 1)
	go func() { done <- h.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if h.Shutdown(stop) != nil {
		_ = h.Close() // a file that is still arriving
	}
	s.Wait() // a load that runs undoes what it did
	return nil
}
