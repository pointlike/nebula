// Package dashboard serves the embedded local run inspector.
package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"time"

	"nebula/internal/runs"
)

//go:embed dist
var assets embed.FS

func Handler(service runs.Service, database string) http.Handler {
	return handler(service, database, nil, false, nil)
}

func WithInsights(service runs.Service, database string, api *Insights) http.Handler {
	return handler(service, database, nil, false, api)
}

// CoordinatorHandler is mounted behind the coordinator's host and credential checks.
func CoordinatorHandler(service runs.Service, database string, catalogVersion func() uint64, runner bool, api *Insights) http.Handler {
	return handler(service, database, catalogVersion, runner, api)
}

func handler(service runs.Service, database string, catalogVersion func() uint64, runner bool, api *Insights) http.Handler {
	mux := http.NewServeMux()
	revision := service.Store.Revision
	if api != nil && api.Revision != nil {
		revision = api.Revision
	}
	if api != nil && !runner {
		api.routes(mux)
	}
	files, _ := fs.Sub(assets, "dist")
	mux.Handle("/", http.FileServerFS(files))
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		stream(r.Context(), w, service, database, catalogVersion, runner, revision)
	})
	mux.HandleFunc("GET /api/run", func(w http.ResponseWriter, r *http.Request) {
		detail, err := service.Inspect(r.Context(), r.URL.Query().Get("id"), true)
		respond(w, detail, err)
	})
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var after int64
		if q.Has("after") {
			n, err := strconv.ParseInt(q.Get("after"), 10, 64)
			if err != nil || n < 0 {
				http.Error(w, "invalid log cursor", http.StatusBadRequest)
				return
			}
			after = n
		}
		page, err := service.Store.Logs(r.Context(), q.Get("id"), after)
		respond(w, page, err)
	})
	mux.HandleFunc("POST /api/cancel", func(w http.ResponseWriter, r *http.Request) {
		// Require same-origin JavaScript; cross-site forms cannot set this.
		if r.Header.Get("X-Nebula-Action") != "cancel" {
			http.Error(w, "missing cancellation header", http.StatusForbidden)
			return
		}
		ok, err := service.Cancel(r.Context(), r.URL.Query().Get("id"))
		if err == nil && !ok {
			http.Error(w, "Run is no longer active", http.StatusConflict)
			return
		}
		respond(w, ok, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if catalogVersion == nil && host != "localhost" && host != "127.0.0.1" {
			http.Error(w, "expected a local host", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func respond(w http.ResponseWriter, body any, err error) {
	if errors.Is(err, runs.ErrNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	} else {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(body)
	}
}

// Send an initial snapshot on every (re)connect. Poll a single SQLite counter
// while idle, refreshing active runs on heartbeat expiry even after a crash.
func stream(ctx context.Context, w http.ResponseWriter, service runs.Service, database string, catalogVersion func() uint64, runner bool, revision func(context.Context) (int64, error)) {
	w.Header().Set("Content-Type", "text/event-stream")
	controller := http.NewResponseController(w)
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	var previous int64 = -1
	var current, previousCatalog uint64
	var check time.Time
	for {
		version, err := revision(ctx)
		if err != nil {
			return
		}
		if catalogVersion != nil {
			current = catalogVersion()
		}
		if current != previousCatalog || version != previous || (!check.IsZero() && time.Now().After(check)) {
			list, err := service.List(ctx)
			if err != nil {
				return
			}
			previous, check = version, time.Time{}
			previousCatalog = current
			for _, run := range list {
				if run.Status == "running" {
					check = time.Now().Add(time.Second)
					break
				}
			}
			data, err := json.Marshal(struct {
				Database    string         `json:"database"`
				Runs        []runs.Summary `json:"runs"`
				Coordinator bool           `json:"coordinator,omitempty"`
				Catalog     uint64         `json:"catalog,omitempty"`
				Runner      bool           `json:"runner"`
			}{database, list, catalogVersion != nil, current, runner})
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil || controller.Flush() != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
