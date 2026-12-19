package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/runs"
)

func ui(ctx context.Context, args []string, logs io.Writer) error {
	flags := flag.NewFlagSet("ui", flag.ContinueOnError)
	flags.SetOutput(logs)
	path := flags.String("db", "runs.db", "SQLite history file")
	objects := flags.String("artifacts", "", "include artifacts in storage reports")
	file := flags.String("config", "", "retention settings for storage reports")
	port := flags.Int("port", 7331, "local HTTP port (0 selects a free port)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *path == "" {
		return errors.New("usage: nebula ui [--db PATH] [--port PORT]")
	}
	var cfg serverConfig
	if err := readConfig(*file, &cfg); err != nil {
		return err
	}
	store, err := history.Open(ctx, *path)
	if err != nil {
		return err
	}
	defer store.Close()
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return err
	}
	api, closeInsights := startInsights(ctx, *path, logs, nil)
	defer closeInsights()
	if api != nil {
		api.Storage = maintenance.Service{Path: *path, Artifacts: *objects, Retention: cfg.Retention}
	}
	server := http.Server{
		Handler:           dashboard.WithInsights(runs.Service{Store: store}, *path, api),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	fmt.Fprintf(logs, "Nebula dashboard: http://%s  (%s)\n", listener.Addr(), *path)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
