//go:build unix

package local_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/local"
)

func testRunner(t *testing.T) local.Runner {
	t.Helper()
	dir := t.TempDir()
	store, err := artifact.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return local.Runner{Store: store, TempDir: dir}
}

func TestCacheIdentity(t *testing.T) {
	r := testRunner(t)
	tool := filepath.Join(t.TempDir(), "compiler")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho one\n"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := local.Command{
		Argv:    []string{"sh", "-c", `echo "$MODE:$1" > a; echo b > b`, "test", "1"},
		Env:     map[string]string{"MODE": "debug"},
		Outputs: []string{"a", "b"},
		Cache:   &local.CacheOptions{Tools: []string{tool}},
	}
	check := func(project, status string, spec local.Command) {
		t.Helper()
		data, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		result, err := r.Handler(project, false)(t.Context(), data)
		if err != nil || result.Cache == nil || result.Cache.Status != status {
			t.Fatalf("want %s, got %+v: %v", status, result.Cache, err)
		}
	}
	check("p", "miss", cmd)
	cmd.Outputs = []string{"b", "a"}
	check("p", "hit", cmd)
	check("other", "miss", cmd)
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho two\n"), 0755); err != nil {
		t.Fatal(err)
	}
	check("p", "miss", cmd)
	cmd.Argv[4] = "2"
	check("p", "miss", cmd)
	cmd.Env["MODE"] = "release"
	check("p", "miss", cmd)
	cmd.Cache.Version = "2"
	check("p", "miss", cmd)
	cmd.Outputs = []string{"a"}
	check("p", "miss", cmd)
	check("p", "hit", cmd)
	cmd.Cache.Tools = []string{"absent-nebula-tool"}
	check("p", "bypass", cmd)
}

func TestCacheWaiterAttemptTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready, signal := context.WithCancel(ctx)
	defer signal()
	r := testRunner(t)
	r.Logs = cancelOnOutput{signal}
	handle := r.Handler("demo", false)
	input := json.RawMessage(`{"argv":["sh","-c","echo ready; exec sleep 15"],"outputs":["out"],"cache":{}}`)
	done := make(chan error, 1)
	go func() {
		_, err := handle(ctx, input)
		done <- err
	}()
	<-ready.Done()
	waiter, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	result, err := handle(waiter, input)
	if !errors.Is(err, context.DeadlineExceeded) || result.Usage != nil || ctx.Err() != nil {
		t.Errorf("waiter did not expire independently: %+v, %v", result, err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("original build: %v", err)
	}
}

func TestIdenticalBuildsShareOneProcessAndRepairStaleObjects(t *testing.T) {
	r := testRunner(t)
	marker := filepath.Join(t.TempDir(), "calls")
	cmd := local.Command{
		Argv:    []string{"sh", "-c", `echo ran >> "$1"; echo value > out`, "test", marker},
		Outputs: []string{"out"},
		Cache:   &local.CacheOptions{},
	}
	payload, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	handle := r.Handler("demo", false)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := handle(t.Context(), payload); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls, err := os.ReadFile(marker); err != nil || string(calls) != "ran\n" {
		t.Fatalf("expected one launch, got %q: %v", calls, err)
	}
	warm, err := handle(t.Context(), payload)
	if err != nil || warm.Cache.Status != "hit" || warm.Usage != nil {
		t.Fatalf("expected hit: %+v, %v", warm, err)
	}
	var ref artifact.Ref
	if err := json.Unmarshal(warm.Output, &ref); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(r.TempDir, "sha256", strings.TrimPrefix(ref.Digest, "sha256:")+".tar")
	for _, reason := range []string{"missing artifact", "invalid artifact"} {
		if reason == "missing artifact" {
			err = os.Remove(file)
		} else {
			err = os.WriteFile(file, make([]byte, ref.Size), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		result, err := handle(t.Context(), payload)
		if err != nil || result.Cache.Status != "miss" || result.Cache.Reason != reason {
			t.Fatalf("expected %s: %+v, %v", reason, result.Cache, err)
		}
		if err := r.Store.Verify(t.Context(), ref); err != nil {
			t.Fatalf("object was not restored: %v", err)
		}
	}
}

func TestFailuresAndBypassDoNotPopulateCache(t *testing.T) {
	r := testRunner(t)
	ok := json.RawMessage(`{"argv":["sh","-c","echo ok > out"],"outputs":["out"],"cache":{}}`)
	if result, err := r.Handler("demo", true)(t.Context(), ok); err != nil || result.Cache.Status != "bypass" ||
		result.Usage == nil || result.Usage.CPUSource == "" || result.Usage.ProcessUs <= 0 || result.Usage.ArtifactUs <= 0 {
		t.Fatalf("disabled: %+v, %v", result.Cache, err)
	}
	handle := r.Handler("demo", false)
	for _, invalid := range []string{
		`{"argv":["sh","-c","echo broken > out; exit 1"],"outputs":["out"],"cache":{}}`,
		`{"argv":["true"],"cache":{}}`,
		`{"argv":["true"],"outputs":["absent"],"cache":{}}`,
	} {
		if _, err := handle(t.Context(), json.RawMessage(invalid)); err == nil {
			t.Fatalf("unexpected success: %s", invalid)
		}
	}
	if _, err := os.Stat(filepath.Join(r.TempDir, "cache")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected cache index: %v", err)
	}
	if result, err := handle(t.Context(), ok); err != nil || result.Cache.Status != "miss" {
		t.Fatalf("first valid build: %+v, %v", result.Cache, err)
	}
}
