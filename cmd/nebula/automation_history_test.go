package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/access"
	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

func TestAutomationAPI(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "automation.db")
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c := coordinator{ledger: ledger}
	mux := http.NewServeMux()
	c.automationRoutes(mux)
	ctx = context.WithValue(ctx, principalKey{}, ledger.Access.System(access.Admin))
	get := func(url string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/automation/"+url, nil))
		if w.Code != status || status == 200 && !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s: %d %s", url, w.Code, w.Body)
		}
		return w.Body.String()
	}
	_, err = ledger.Catalog.Publish(ctx, project.Project{Name: "demo", Pipelines: project.PipelineSet{
		"build": {Entry: "a.ts", Sources: map[string]string{"a.ts": catalogEntry}},
	}}, "published")
	if err != nil {
		t.Fatal(err)
	}
	s := ledger.Catalog.Triggers
	tr, err := s.Edit(ctx, trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{
		Name: "post", Kind: "webhook", Pipeline: "build", Authentication: "bearer", SecretEnv: "PRIVATE_KEY",
	}}, "save")
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"body":{"text":"private-text"}}`
	one, _, err := s.Receive(ctx, tr, "first", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	tr.KeepPayload, tr.Owner = true, ""
	tr, err = s.Edit(ctx, tr, "save")
	if err != nil {
		t.Fatal(err)
	}
	two, _, err := s.Receive(ctx, tr, "second", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if data := get("deliveries/"+one, 200); strings.Contains(data, "private-text") || !strings.Contains(data, one) {
		t.Fatal(data)
	}
	if data := get("deliveries/"+two, 200); !strings.Contains(data, body) || strings.Contains(data, one) {
		t.Fatal(data)
	}
	for _, url := range []string{"summary", "activity?range=7d&project=demo&pipeline=build&scope=deliveries&page=1&search=second"} {
		if data := get(url, 200); !strings.Contains(data, two) || strings.Contains(data, "private-text") || strings.Contains(data, "PRIVATE_KEY") {
			t.Fatal(data)
		}
	}
	get("receipts?page=0", 400)
	get("receipts?page=1", 200)
	get("events/"+one, 404)
	get("deliveries/missing", 404)
	for _, query := range []string{"page=-1", "range=1y", "scope=other", "status=passed", "pipeline=build", "search=%00"} {
		get("activity?"+query, 400)
	}
}
