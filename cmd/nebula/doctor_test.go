package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/fleet"
	"nebula/internal/history"
	"nebula/internal/release"
	"nebula/internal/scheduler"
)

func doctorFinding(t *testing.T, d fleet.Diagnostics, check, level string) string {
	t.Helper()
	for _, v := range d.Findings {
		if v.Check == check {
			if v.Level != level || v.Detail == "" || level != "ok" && v.Remedy == "" {
				t.Fatalf("want %s, got %+v", level, v)
			}
			return v.Detail
		}
	}
	t.Fatalf("missing %s: %+v", check, d)
	return ""
}

func TestDoctorLocalAndLive(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("NEBULA_SERVER", "invalid")
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	path := filepath.Join(dir, "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range []engine.Event{
		{Kind: engine.Started, At: 1},
		{Kind: engine.Authorized, At: 2, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "private-worker"}}},
	} {
		if err := store.Append(ctx, "private-run", i, e); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	var out bytes.Buffer
	if err := run(ctx, []string{"doctor"}, &out, io.Discard); err != nil || out.String() != "doctor: OK\n" {
		t.Fatalf("local check: %q, %v", out.String(), err)
	}
	base := managedCoordinator(t, path)
	coordinatorQuery(t, ctx, base)("", "/api/doctor", "", 401)
	out.Reset()
	if err := run(ctx, []string{"doctor", "--json", "--server=" + base}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var report fleet.Diagnostics
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || strings.Contains(out.String(), "private-") {
		t.Fatalf("invalid or sensitive report: %s (%v)", out.String(), err)
	}
	doctorFinding(t, report, "database", "ok")
	doctorFinding(t, report, "leadership", "ok")
	doctorFinding(t, report, "agents", "ok")
	if detail := doctorFinding(t, report, "attempts", "warning"); !strings.Contains(detail, "no recorded outcome: 1") {
		t.Fatal(detail)
	}
	for _, extra := range [][]string{{"--db", path}, {"--artifacts", dir}, {"--postgres"}} {
		if err := run(ctx, append([]string{"doctor", "--server", base}, extra...), io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted live check with %v", extra)
		}
	}
}

func TestDoctorReportsFailuresWithoutRepair(t *testing.T) {
	ctx := t.Context()
	t.Setenv("NEBULA_TOKEN", "private-token")
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/private-bucket/.nebula-owner" {
			t.Errorf("unexpected S3 request: %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "private-storage-error", http.StatusNotFound)
	}))
	defer s3.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "private-history.db")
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
	objects, err := artifact.OpenS3(dir, artifact.S3Config{Endpoint: s3.URL, Bucket: "private-bucket", AccessKey: "private-key", SecretKey: "private-secret"})
	if err != nil {
		t.Fatal(err)
	}
	s := scheduler.New(scheduler.Config{})
	c := coordinator{store: db, ledger: ledger, hub: cluster.NewHub(s, ledger, db), scheduler: s,
		objects: objects, artifacts: dir, certExpires: time.Now().Add(-time.Hour).UnixMicro()}
	server := httptest.NewServer(http.HandlerFunc(c.doctor))
	defer server.Close()
	args := []string{"doctor", "--server", server.URL}
	var out bytes.Buffer
	if err := run(ctx, append(args, "--json"), &out, io.Discard); err == nil || strings.Contains(out.String()+err.Error(), "private-") {
		t.Fatalf("expected sanitized failure: %s (%v)", out.String(), err)
	}
	var d fleet.Diagnostics
	if err := json.Unmarshal(out.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	doctorFinding(t, d, "tls", "error")
	doctorFinding(t, d, "artifacts", "error")
	db.Close()
	out.Reset()
	if err := run(ctx, args, &out, io.Discard); err == nil || !strings.Contains(out.String(), "Cannot read recent SQLite history") || !strings.Contains(out.String(), "Check journal access") {
		t.Fatalf("incomplete text report: %s (%v)", out.String(), err)
	}
}

func TestDoctorFleetWarnings(t *testing.T) {
	var d doctorReport
	a := fleet.Agent{Connected: true, Healthy: true, Version: "other", Protocol: release.Current().MinProtocol,
		CertExpires: time.Now().Add(24 * time.Hour).UnixMicro()}
	a.ID, a.Capacity.CPUMillis, a.Used.CPUMillis, a.Used.Memory = "worker", 1000, 900, 1024
	d.agents([]fleet.Agent{a}, map[string]agentGrant{"worker": {}, "missing": {}, "disabled": {Disabled: true}})
	d.scheduling(scheduler.Stats{Agents: 1, Ready: 1, Blocked: scheduler.BlockedStats{NoAgent: 1}})
	for check, want := range map[string]string{
		"agents": "Offline: 1", "resources": "CPU 1, memory 0", "scheduling": "1 without an eligible agent",
		"versions": "build: 1", "agent-tls": "expires",
	} {
		if detail := doctorFinding(t, d.Diagnostics, check, "warning"); !strings.Contains(detail, want) {
			t.Errorf("%s: %q", check, detail)
		}
	}
}
