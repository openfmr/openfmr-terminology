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
	"time"

	"github.com/openfmr/openfmr-terminology/internal/answer"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/server"
	"github.com/openfmr/openfmr-terminology/internal/store"
)

// release is set when a release is built.
var release = "dev"

func serve(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	f.SetOutput(out)
	listen := f.String("listen", "127.0.0.1:8170", "address and port")
	openRead := f.Bool("open", false, "let everyone who reaches this address read, without a token")
	closure := f.Bool("closure", false, "also answer $closure, which keeps the codes that others send for it in the database")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return errors.New("serve has only options")
	}
	token := os.Getenv("OPENFMR_TERMINOLOGY_READ_TOKEN")
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return errors.New("-listen must have an address and a port, such as 127.0.0.1:8170")
	}
	if ip := net.ParseIP(host); token == "" && !*openRead && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("other computers could reach this address. Set OPENFMR_TERMINOLOGY_READ_TOKEN, or use -open if only those who may read can reach it")
	}
	if token != "" && *openRead {
		return errors.New("choose either OPENFMR_TERMINOLOGY_READ_TOKEN or -open")
	}
	if token != "" && len(token) < 20 {
		return errors.New("OPENFMR_TERMINOLOGY_READ_TOKEN must have at least 20 characters")
	}
	address := os.Getenv("OPENFMR_TERMINOLOGY_DATABASE_URL")
	if address == "" {
		return errors.New("OPENFMR_TERMINOLOGY_DATABASE_URL is not set")
	}
	db, err := database.OpenToRead(ctx, address)
	if err != nil {
		return err
	}
	defer db.Close()
	if ok, err := database.Current(ctx, db); err != nil {
		return err
	} else if !ok {
		return errors.New("the tables are not up to date; run migrate first")
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	s := &server.Server{DB: db, Log: slog.New(slog.NewJSONHandler(logs, nil)), Token: token, Release: release}
	if *closure {
		if s.Closures, err = database.OpenToChange(ctx, address); err != nil {
			return err
		}
		defer s.Closures.Close()
	}
	h := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		ErrorLog: slog.NewLogLogger(slog.DiscardHandler, 0)}
	fmt.Fprintf(out, "The FHIR address is http://%s/fhir\n", listener.Addr())
	done := make(chan error, 1)
	go func() { done <- h.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return h.Shutdown(stop)
}

// setDefault chooses which version answers when nobody names one.
func setDefault(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("give the address of a code system and the version that answers when none is named, or only the address to forget the choice")
	}
	db, err := open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if len(args) == 1 {
		if err := store.ForgetDefault(ctx, db, args[0]); err != nil {
			return err
		}
		fmt.Fprintln(out, "No version is chosen now.")
		return nil
	}
	var list []answer.Version
	if err := answer.In(ctx, db, nil, func(t *answer.Tx) (err error) { list, err = t.Versions(args[0]); return }); err != nil {
		return err
	}
	if !answer.Check(list, args[1]) {
		return errors.New("this version is not loaded; the command list shows those that are")
	}
	if err := store.SetDefault(ctx, db, args[0], args[1]); err != nil {
		return err
	}
	fmt.Fprintln(out, "Chosen. It answers from now on when a question names no version.")
	return nil
}
