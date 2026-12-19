package main

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/project"
	"nebula/internal/trigger"
)

// Like catalog launch parameters, retained inputs and payloads are available
// only on explicit detail reads through the coordinator's administrator mux.
func (c *coordinator) automationRoutes(mux *http.ServeMux) {
	store := c.ledger.Catalog.Triggers
	mux.HandleFunc("GET /api/automation/summary", func(w http.ResponseWriter, r *http.Request) {
		summary, err := store.Summary(r.Context(), time.Now())
		catalogHistoryResponse(w, r, summary, err)
	})
	mux.HandleFunc("GET /api/automation/activity", func(w http.ResponseWriter, r *http.Request) {
		q, err := activityQuery(r.URL.Query(), time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		page, err := store.Activity(r.Context(), q)
		catalogHistoryResponse(w, r, page, err)
	})
	mux.HandleFunc("GET /api/automation/receipts", func(w http.ResponseWriter, r *http.Request) {
		q, err := activityQuery(r.URL.Query(), time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		items, err := store.Receipts(r.Context(), q.Source, q.Project, q.Page)
		catalogHistoryResponse(w, r, items, err)
	})
	mux.HandleFunc("GET /api/automation/events/{id}", func(w http.ResponseWriter, r *http.Request) {
		trace, err := store.EventTrace(r.Context(), r.PathValue("id"))
		traceResponse(w, r, trace, err)
	})
	mux.HandleFunc("GET /api/automation/deliveries/{id}", func(w http.ResponseWriter, r *http.Request) {
		trace, err := store.DeliveryTrace(r.Context(), r.PathValue("id"))
		traceResponse(w, r, trace, err)
	})
}

func traceResponse(w http.ResponseWriter, r *http.Request, trace trigger.Trace, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	catalogHistoryResponse(w, r, trace, err)
}

func activityQuery(v url.Values, now time.Time) (trigger.ActivityQuery, error) {
	q := trigger.ActivityQuery{
		Project: v.Get("project"), Pipeline: v.Get("pipeline"), Trigger: v.Get("trigger"), Source: v.Get("source"),
		Search: v.Get("search"), Status: v.Get("status"), Page: 1, Until: now.UnixMicro(),
	}
	if q.Project != "" && !project.ValidID(q.Project) || q.Pipeline != "" && (q.Project == "" || !project.ValidID(q.Pipeline)) {
		return q, errors.New("invalid project or pipeline")
	}
	switch v.Get("range") {
	case "", "24h":
		q.Since = now.Add(-24 * time.Hour).UnixMicro()
	case "7d":
		q.Since = now.Add(-7 * 24 * time.Hour).UnixMicro()
	case "all":
	default:
		return q, errors.New("invalid activity range")
	}
	switch v.Get("scope") {
	case "":
	case "deliveries":
		q.Deliveries = true
	default:
		return q, errors.New("invalid activity scope")
	}
	switch q.Status {
	case "", "pending", "invalid", "filtered", "submitted", "signal", "ignored":
	default:
		return q, errors.New("invalid activity status")
	}
	if value := v.Get("page"); value != "" {
		page, err := strconv.ParseInt(value, 10, 32)
		if err != nil || page < 1 {
			return q, errors.New("expected a positive page number")
		}
		q.Page = int(page)
	}
	for _, text := range []string{q.Search, q.Source, q.Trigger} {
		if len(text) > 512 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return q, errors.New("expected up to 512 bytes of valid text per filter")
		}
	}
	if len(strings.Fields(q.Search)) > 16 {
		return q, errors.New("expected at most 16 search terms")
	}
	return q, nil
}
