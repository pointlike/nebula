package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"

	"nebula/internal/access"
	"nebula/internal/history"
	"nebula/internal/runs"
)

func signalCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("signal", flag.ContinueOnError)
	f.SetOutput(logs)
	db := f.String("db", "", "send directly to a local history file")
	server := f.String("server", "", "coordinator URL (default: NEBULA_SERVER or local coordinator)")
	var m history.Signal
	f.StringVar(&m.ID, "id", "", "stable message ID for retrying the same delivery")
	f.StringVar(&m.Key, "key", "", "correlation key from the pipeline")
	data := f.String("data", "null", "JSON signal payload (up to 64 KiB)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 2 || m.ID == "" || m.Key == "" || (*db != "" && *server != "") {
		return errors.New("usage: nebula signal [--db PATH | --server URL] --id MESSAGE --key KEY [--data JSON] RUN NAME")
	}
	m.Run, m.Name, m.Data = f.Arg(0), f.Arg(1), json.RawMessage(*data)
	if err := history.ValidateSignal(m); err != nil {
		return err
	}
	if *db == "" {
		if *server == "" {
			*server = defaultServer()
		}
		return client(ctx, *server, "/api/signal", m, out)
	}
	// Match the JSON encoding of --server, including on a later retry
	// through a different transport.
	var compact bytes.Buffer
	if err := json.Compact(&compact, m.Data); err != nil {
		return err
	}
	m.Data = compact.Bytes()
	store, err := history.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer store.Close()
	duplicate, err := store.SendSignal(ctx, m)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(signalReceipt(m, duplicate))
}

func signalReceipt(m history.Signal, duplicate bool) map[string]string {
	status := "accepted"
	if duplicate {
		status = "duplicate"
	}
	return map[string]string{"id": m.ID, "status": status}
}

func (c *coordinator) signal(w http.ResponseWriter, r *http.Request) {
	u := principal(r)
	if u.Name == access.Runner {
		http.Error(w, "method not allowed", 405)
		return
	}
	var m history.Signal
	if err := decodeBody(w, r, 80<<10, &m); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			http.Error(w, "signal envelope too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid signal envelope", http.StatusBadRequest)
		}
		return
	}
	if !c.canRunAction(r.Context(), u, m.Run, "signal") {
		http.Error(w, "access denied", 403)
		return
	}
	duplicate, err := c.store.SendSignal(r.Context(), m)
	switch {
	case err == nil:
		c.audit(u.Name, "signal", m.Run, "accepted")
		if !duplicate {
			c.notifyWake()
		}
		catalogResponse(w, http.StatusAccepted, signalReceipt(m, duplicate), nil)
	case errors.Is(err, runs.ErrNotFound):
		http.Error(w, "run not found", http.StatusNotFound)
	case errors.Is(err, history.ErrSignalInvalid):
		http.Error(w, "invalid signal", http.StatusUnprocessableEntity)
	case errors.Is(err, history.ErrSignalLimit):
		http.Error(w, "signal limit exceeded", http.StatusRequestEntityTooLarge)
	case errors.Is(err, history.ErrSignalClosed), errors.Is(err, history.ErrSignalConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, "signal inbox unavailable", http.StatusServiceUnavailable)
	}
}
