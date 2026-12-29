package dashboard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestEventPageIsolation(t *testing.T) {
	s := &observedStore{Store: scopedDB(t)}
	var catalog uint64
	h := dashboard.CoordinatorHandler(runs.Service{Store: s}, "private.db", func() uint64 { return catalog }, false, nil)
	read := func(a *dashboard.Access, extra string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(dashboard.WithAccess(t.Context(), a), 2*time.Second)
		defer cancel()
		w := streamWriter{httptest.NewRecorder(), cancel}
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/events?delta&"+extra, nil))
		var page runs.Page
		if err := json.Unmarshal([]byte(strings.TrimPrefix(w.Body.String(), "data: ")), &page); err != nil {
			t.Fatalf("snapshot: %v: %s", err, w.Body)
		}
		var ids []string
		for _, r := range page.Runs {
			ids = append(ids, r.ID)
		}
		return strings.Join(ids, ",")
	}
	project := &dashboard.Access{Projects: []string{"a"}}
	if got := read(project, ""); got != "top,init" {
		t.Fatal(got)
	}
	if got := read(&dashboard.Access{Projects: []string{"a"}}, ""); got != "top,init" {
		t.Fatal(got)
	}
	if got := read(project, "status=failed"); got != "init" {
		t.Fatal(got)
	}
	if got := read(&dashboard.Access{Pipelines: []string{"b/ci"}}, ""); got != "job,old" {
		t.Fatal(got)
	}
	if got := read(&dashboard.Access{All: true}, ""); !strings.Contains(got, "local") {
		t.Fatal(got)
	}
	if got := read(&dashboard.Access{}, ""); got != "" {
		t.Fatal(got)
	}
	catalog++
	prev := s.reads.Load()
	read(&dashboard.Access{}, "")
	if s.reads.Load() != prev+1 {
		t.Fatal("did not refresh catalog")
	}
}

func TestEventPageResamplesLiveState(t *testing.T) {
	db := scopedDB(t)
	appendEvents(t, db, "active", engine.Event{Kind: engine.Started, At: time.Now().UnixMicro()})
	phase := "queued"
	service := runs.Service{Store: db, Live: func([]string) map[string]runs.Execution { return map[string]runs.Execution{"active": {Phase: phase}} }}
	h := dashboard.Handler(service, "test")
	for _, want := range []string{"queued", "running", "waiting"} {
		phase = want
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		w := streamWriter{httptest.NewRecorder(), cancel}
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/events?delta", nil))
		cancel()
		var p runs.Page
		if json.Unmarshal([]byte(strings.TrimPrefix(w.Body.String(), "data: ")), &p) != nil || len(p.Runs) == 0 || p.Runs[0].ID != "active" || p.Runs[0].Phase != want {
			t.Fatalf("expected live %s: %s", want, w.Body)
		}
	}
}
