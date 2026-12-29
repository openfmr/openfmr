package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/notify"
	"github.com/openfmr/openfmr/internal/server"
	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/terminology"
)

func runServe(ctx context.Context, _ []string, _ io.Writer) error {
	databaseURL, err := config.Require(config.DatabaseURL)
	if err != nil {
		return err
	}
	publicURL, err := config.Require(config.PublicURL)
	if err != nil {
		return err
	}
	if u, err := url.Parse(publicURL); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("%s must be a web address, such as https://fhir.example.org", config.PublicURL)
	}
	address := os.Getenv(config.Listen)
	if address == "" {
		address = config.DefaultListen
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	return serve(ctx, listener, databaseURL, publicURL, http.NewServeMux())
}

// serve runs the FHIR server until ctx is cancelled. It closes the listener.
func serve(ctx context.Context, listener net.Listener, databaseURL, publicURL string, mux *http.ServeMux) error {
	defer listener.Close()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	fhirServer := server.New(db, auth.New(db), log, publicURL, version())
	if address := os.Getenv(config.TerminologyURL); address != "" {
		if fhirServer.Terminology, err = terminology.New(address, os.Getenv(config.TerminologyToken), log); err != nil {
			return fmt.Errorf("%s %w", config.TerminologyURL, err)
		}
	}
	fhirServer.Register(mux)

	stop, cancel := context.WithCancel(ctx)
	sent := make(chan struct{})
	go func() { notify.Run(stop, db, log); close(sent) }()
	indexed := make(chan struct{})
	go func() { db.KeepSearchReady(stop, publicURL, log); close(indexed) }()
	defer func() { cancel(); <-sent; <-indexed }() // before the database is closed
	log.Info("starting", "public_url", publicURL)
	return listen(ctx, listener, mux, log)
}

// listen answers requests until ctx is cancelled, then lets running requests finish.
func listen(ctx context.Context, listener net.Listener, mux *http.ServeMux, log *slog.Logger) error {
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	stopped := make(chan error, 1)
	go func() {
		<-ctx.Done()
		log.Info("stopping")
		wait, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stopped <- srv.Shutdown(wait)
	}()
	log.Info("listening", "address", listener.Addr().String())
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped
}
