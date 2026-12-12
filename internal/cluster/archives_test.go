package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/local"
	"nebula/internal/scheduler"
)

func archiveStore(t *testing.T, dir string) *artifact.Store {
	t.Helper()
	store, err := artifact.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// Exercise the real offer, authorization, HTTP transfers, and receipt. Probe
// the boundaries while the offer is pending, including before Release runs.
func TestAttemptArchives(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ledger, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), ledger, history)
	objects := archiveStore(t, t.TempDir())
	src := t.TempDir()
	for _, name := range []string{"keep", "omit"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	input, err := objects.Snapshot(ctx, src, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	private, err := objects.Snapshot(ctx, src, []string{"omit"})
	if err != nil {
		t.Fatal(err)
	}
	archives := h.Archives(objects)
	denied := func(method, agent, attempt, digest string) {
		t.Helper()
		r := httptest.NewRequest(method, "/", nil)
		r.SetPathValue("digest", digest)
		r.Header.Set("X-Nebula-Agent", agent)
		r.Header.Set("X-Nebula-Attempt", attempt)
		w := httptest.NewRecorder()
		archives(w, r)
		if w.Code != http.StatusForbidden || attempt != "" && strings.Contains(w.Body.String(), attempt) {
			t.Errorf("%s: expected private refusal, got status %d", method, w.Code)
		}
	}
	key := token()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/agent", func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"workspace.snapshot"})
	})
	mux.HandleFunc("/api/artifacts/{digest}", func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Nebula-Attempt")
		if r.Header.Get("Authorization") != "Bearer "+key || !validToken(id) || strings.Contains(r.RequestURI, id) {
			t.Error("invalid credentials or secret in archive URL")
		}
		digest := r.PathValue("digest")
		denied(r.Method, "stranger", id, digest)
		denied(r.Method, "builder", "", digest)
		denied(r.Method, "builder", token(), digest)
		denied("GET", "builder", id, private.Digest)
		archives(w, r)
		if r.Method == "PUT" {
			denied("PUT", "builder", id, private.Digest)
			denied("GET", "builder", id, digest)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	dir := t.TempDir()
	worker := archiveStore(t, dir)
	capacity := scheduler.Resources{CPUMillis: 1000}
	a := Agent{
		Info: scheduler.Agent{ID: "builder", Handlers: []string{"workspace.snapshot"}, Capacity: capacity},
		Dir:  dir, Store: worker, Server: server.URL, Key: key, Logs: io.Discard,
		Workspace: local.Runner{Store: worker, TempDir: dir}.Workspace,
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for h.Scheduler.Stats().Agents == 0 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	payload, err := json.Marshal(map[string]any{"input": input, "paths": []string{"keep"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.Offer(ctx, engine.Assignment{
		Run: "job", Agent: "builder", Handler: "workspace.snapshot", Scope: 1, Invocation: 2,
		Attempt: 1, Input: payload, Options: scheduler.Options{Resources: capacity},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	var attempt string
	h.mu.Lock()
	for id := range h.peers["builder"].pending {
		attempt = id
	}
	h.mu.Unlock()
	if !validToken(attempt) {
		t.Fatal("no accepted offer")
	}
	denied("GET", "builder", attempt, input.Digest)
	denied("PUT", "builder", attempt, input.Digest)
	result, err := res.Start(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var output artifact.Ref
	if err := json.Unmarshal(result.Output, &output); err != nil || output == input || output == private {
		t.Fatal("missing or unexpected snapshot")
	}
	if err := objects.Verify(ctx, output); err != nil {
		t.Fatal(err)
	}
	denied("GET", "builder", attempt, input.Digest)
	denied("PUT", "builder", attempt, output.Digest)
}

func TestArchiveSelection(t *testing.T) {
	objects := archiveStore(t, t.TempDir())
	ref, err := objects.Snapshot(t.Context(), t.TempDir(), []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	f, err := objects.Archive(ref.Digest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	body, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHub(nil, nil, nil)
	id := token()
	o := &offer{started: true}
	h.peers["builder"] = &peer{registered: true, pending: map[string]*offer{id: o}}
	archives := h.Archives(objects)
	check := func(t *testing.T, method string, code int) {
		t.Helper()
		r := httptest.NewRequest(method, "/", bytes.NewReader(body))
		r.SetPathValue("digest", ref.Digest)
		r.Header.Set(agentHeader, "builder")
		r.Header.Set(attemptHeader, id)
		w := httptest.NewRecorder()
		archives(w, r)
		if w.Code != code {
			t.Errorf("%s got %d, want %d", method, w.Code, code)
		}
	}
	for _, tc := range []struct {
		handler, fields string
		get, put        int
	}{
		{"exec", `"outputs":["out"]`, 200, 204},
		{"exec", `"outputs":[],"paths":["out"]`, 200, 403},
		{"workspace.exec", `"outputs":["out"]`, 200, 403},
		{"workspace.snapshot", `"paths":[]`, 200, 403},
		{"echo", `"outputs":["out"]`, 403, 403},
		{"workspace.other", `"paths":["out"]`, 403, 403},
	} {
		t.Run(tc.handler, func(t *testing.T) {
			data := `{"input":{"kind":"tree","digest":"` + ref.Digest + `"},` + tc.fields + `}`
			o.archives = grantArchives(tc.handler, json.RawMessage(data))
			check(t, "GET", tc.get)
			check(t, "PUT", tc.put)
		})
	}
	o.archives = grantArchives("exec", json.RawMessage(`{"input":{"kind":"blob","digest":"`+ref.Digest+`"}}`))
	check(t, "GET", 403)
	o.archives = archiveGrant{input: ref.Digest, upload: true}
	o.stopping = true
	check(t, "GET", 403)
	check(t, "PUT", 403)
	// A receipt expected by a fresh coordinator is not a running offer.
	h.missing[id] = &missing{agent: "builder", expires: time.Now().Add(lease)}
	h.peers["builder"] = &peer{registered: true}
	check(t, "GET", 403)
	check(t, "PUT", 403)
}

func TestAgentRefusesCredentialRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			t.Error("followed agent redirect")
			return
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer server.Close()
	dir := t.TempDir()
	a := Agent{Server: server.URL, Store: archiveStore(t, dir), Dir: dir, Logs: io.Discard, Info: scheduler.Agent{ID: "builder"}}
	ref := artifact.Ref{Kind: "tree", Digest: "sha256:" + strings.Repeat("0", 64)}
	id := token()
	if err := a.transfer(t.Context(), id, ref, false); err == nil || strings.Contains(err.Error(), id) {
		t.Fatal("did not reject redirect privately")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := a.Run(ctx); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatal("did not reject enrollment redirect")
	}
}
