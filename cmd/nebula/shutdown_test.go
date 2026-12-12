package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

// Freeze the only eligible agent. The ready command is a deterministic
// barrier: it can run only after undrain, even if that is after a restart.
func TestCoordinatorShutdown(t *testing.T) {
	for _, grace := range []string{"0s", "5s"} {
		t.Run(grace, func(t *testing.T) {
			t.Setenv("NEBULA_TOKEN", "test-admin")
			t.Setenv("NEBULA_RUN_TOKEN", "")
			t.Setenv("NEBULA_AGENT_TOKEN", "")
			dir := t.TempDir()
			path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "job.ts")
			if err := os.WriteFile(entry, []byte(`import {pipeline,step} from "@nebula/sdk"
				export default pipeline("digest", () => step("sha256")("input"))`), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
			defer stop()
			s, err := orchestration.CaptureSubmission(ctx, entry, "", "")
			if err != nil {
				t.Fatal(err)
			}
			s.Timeout = 10 * time.Second
			post, _ := json.Marshal(submission{ID: "fresh", Program: s, Detach: true})
			live, shutdown := context.WithCancel(ctx)
			log := notices{make(chan string, 64)}
			done := make(chan error, 1)
			go func() {
				done <- serve(live, []string{"--listen", "127.0.0.1:0", "--db", path, "--shutdown-grace", grace}, log)
				close(done)
			}()
			defer func() { shutdown(); <-done }()
			base := log.expect(t, "Nebula coordinator: ")
			request := coordinatorQuery(t, ctx, base)
			action := func(name string) {
				t.Helper()
				request("test-admin", "/api/control", `{"action":"`+name+`","id":"local"}`, 200)
			}
			action("drain")
			attached := make(chan error, 1)
			go func() {
				var output bytes.Buffer
				err := client(ctx, base, "/api/submit", submission{ID: "first", Program: s}, &output)
				if err == nil && output.String() != fmt.Sprintf("\"%x\"\n", sha256.Sum256([]byte("input"))) {
					err = fmt.Errorf("wrong digest: %s", output.String())
				}
				attached <- err
			}()
			store, err := history.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			waitForRun(t, store, "first", "running")
			shutdown()
			if grace != "0s" {
				log.expect(t, "Draining 1 active runs")
				request("test-admin", "/readyz", "", 503)
				request("test-admin", "/api/submit", string(post), 503)
				action("undrain")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			submitErr := <-attached
			if grace == "0s" {
				if submitErr == nil || !strings.Contains(submitErr.Error(), "run accepted") {
					t.Fatalf("missing restart advice for attached submitter: %v", submitErr)
				}
				events, err := store.Load(ctx, "first")
				if err != nil || len(events) == 0 || events[len(events)-1].Kind != engine.Ready {
					t.Fatalf("queued work lost at shutdown: %v %v", events, err)
				}
				_, base = startChildServer(t, path)
				request = coordinatorQuery(t, ctx, base)
				action("undrain")
			} else if submitErr != nil {
				t.Fatal(submitErr)
			}
			detail := waitForRun(t, store, "first", "passed")
			if len(detail.Nodes) != 2 || detail.Nodes[1].CompletedAttempts != 1 {
				t.Fatalf("wrong effect count: %+v", detail.Nodes)
			}
		})
	}
}
