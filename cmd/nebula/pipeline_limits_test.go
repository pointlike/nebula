package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
)

const limitedPipeline = `
	import { pipeline } from "@nebula/sdk"
	import { signal } from "@nebula/sdk/events"
	const next = signal("next", x => x)
	export default pipeline("limited", async input => {
		await next({key:"one", timeout:"1h"})
		await next({key:"two", timeout:"1h"})
		return input
	}, {jobs: 1, timeout: "2m", queueTimeout: "1s"})
`

func TestRemotePipelineLimits(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "limit.ts")
	if err := os.WriteFile(entry, []byte(limitedPipeline), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEBULA_TOKEN", "test-token")
	received := make(chan orchestration.Snapshot, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub submission
		if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
			t.Error(err)
		}
		received <- sub.Program
	}))
	defer server.Close()
	for _, tc := range []struct {
		flags   []string
		jobs    int
		timeout time.Duration
	}{
		{nil, 1, 2 * time.Minute},
		{[]string{"--timeout", "30s", "--jobs", "4"}, 4, 30 * time.Second},
		{[]string{"--jobs", "0"}, 0, 2 * time.Minute},
	} {
		args := []string{"run", entry, "--remote", "--server", server.URL, "--input", "42"}
		if err := run(t.Context(), append(args, tc.flags...), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		if s := <-received; s.Input != "42" || s.Jobs != tc.jobs || s.Timeout != tc.timeout {
			t.Fatalf("%v: input %s, jobs %d, timeout %v", tc.flags, s.Input, s.Jobs, s.Timeout)
		}
	}
}

func TestCatalogPipelineLimits(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c := ledger.Catalog
	refs, err := c.Publish(ctx, project.Project{Name: "app", Pipelines: map[string]orchestration.Snapshot{
		"job": {Entry: "main.ts", Sources: map[string]string{"main.ts": limitedPipeline}},
	}}, "published")
	if err != nil {
		t.Fatal(err)
	}
	granted, err := c.PrepareGranted(ctx, "app", "job", catalog.Parameters{}, 3*time.Minute)
	if err != nil || granted.Program.Jobs != 1 || granted.Program.Timeout != 2*time.Minute {
		t.Fatalf("granted defaults: %+v %v", granted, err)
	}
	triggered, err := c.Prepare(ctx, "app", "job", catalog.Parameters{Revision: refs["job"]}, true, time.Minute)
	if err != nil || triggered.Program.Jobs != 1 || triggered.Program.Timeout != time.Minute {
		t.Fatalf("trigger defaults: %+v %v", triggered, err)
	}
	if err := ledger.Submit(ctx, "first", "profile", []byte("body"), "", triggered); err != nil {
		t.Fatal(err)
	}
	params, err := c.Parameters(ctx, "app", "job", "first")
	if err != nil || params.Jobs != 1 || params.TimeoutMs != 60000 {
		t.Fatalf("retained parameters: %+v %v", params, err)
	}
	override := catalog.Parameters{Jobs: 3, TimeoutMs: 180000}
	manual, err := c.Prepare(ctx, "app", "job", override, true, 5*time.Minute)
	if err != nil || manual.Program.Jobs != 3 || manual.Program.Timeout != 3*time.Minute {
		t.Fatalf("overrides: %+v %v", manual, err)
	}
	if _, err := c.PrepareGranted(ctx, "app", "job", override, time.Minute); !errors.Is(err, catalog.ErrForbidden) {
		t.Fatalf("unprivileged overrides: %v", err)
	}
}

func TestPortablePipelineLimits(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "run.db"), filepath.Join(dir, "main.ts")
	if err := os.WriteFile(entry, []byte(limitedPipeline), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, tc := range []struct {
		id      string
		flags   []string
		jobs    int
		timeout time.Duration
	}{
		{"default", nil, 1, 2 * time.Minute},
		{"override", []string{"--jobs", "10000", "--timeout", "30s"}, 10000, 30 * time.Second},
	} {
		args := []string{"run", entry, "--db", path, "--id", tc.id}
		if err := run(ctx, append(args, tc.flags...), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		for i, key := range []string{"one", "two"} {
			_, err := store.SendSignal(ctx, history.Signal{Run: tc.id, Name: "next", Key: key, ID: key, Data: json.RawMessage("true")})
			if err != nil {
				t.Fatal(err)
			}
			wake, err := store.NextWake(ctx, "")
			if err != nil || wake.ID != tc.id {
				t.Fatalf("wake %d: %s %v", i, wake.ID, err)
			}
			var snapshot orchestration.Snapshot
			if err := json.Unmarshal(wake.Metadata, &snapshot); err != nil || snapshot.Jobs != tc.jobs || snapshot.Timeout != tc.timeout {
				t.Fatalf("wake %d: jobs %d, timeout %v, err %v", i, snapshot.Jobs, snapshot.Timeout, err)
			}
			err = resumeDue(ctx, store, wake, engine.Run{Definition: "cli-v1:"}, 5*time.Second)
			var wait *engine.WaitingError
			if i == 0 && !errors.As(err, &wait) || i == 1 && err != nil {
				t.Fatalf("wake %d: %v", i, err)
			}
		}
	}
}
