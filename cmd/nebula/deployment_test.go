package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/admin"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
)

func deploymentFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDeploymentJSON(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "operator")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	t.Setenv("BUILDER_TOKEN", "worker")
	t.Setenv("NEBULA_S3_ACCESS_KEY", "access")
	t.Setenv("NEBULA_S3_SECRET_KEY", "secret")
	t.Setenv("NEBULA_S3_SESSION_TOKEN", "")
	if cfg, err := config("../../deploy/config.json"); err != nil || cfg.Agents["builder"].Pool != "build" {
		t.Fatalf("shipped config: %v", err)
	}
	if cfg, err := loadS3("../../deploy/s3.json"); err != nil || cfg.Region != "us-east-1" {
		t.Fatalf("shipped S3 config: %v", err)
	}
	cfg, err := config(deploymentFile(t, `{"schemaVersion":1,"preemptForCritical":false,
		"queues":{"CI":{"weight":1,"maxConcurrentRuns":0},"ci":{"weight":2}},
		"agents":{"A":{"pool":"build","disabled":true},"a":{"pool":"build","disabled":true}}}`))
	if err != nil || cfg.MaxRuns != 128 || len(cfg.Agents) != 2 || len(cfg.Queues) != 2 {
		t.Fatalf("v1 defaults and case-sensitive IDs: %+v, %v", cfg, err)
	}
	if cfg, err := loadS3(deploymentFile(t, `{"schemaVersion":1,"bucket":"test"}`)); err != nil || cfg.Bucket != "test" {
		t.Fatalf("v1 S3 config: %v", err)
	}
	if _, err := config(deploymentFile(t, `{"queues":{"release/linux":{"weight":1}}}`)); err == nil {
		t.Fatal("accepted invalid deployment queue name")
	}
	for _, raw := range []string{
		`null`, `{} {}`, `{"schemaVersion":2}`, `{"schemaVersion":0}`, `{"schemaVersion":null}`,
		`{"schemaVersion":"1"}`, `{"SchemaVersion":1}`, `{"schemaVersion":1,"schemaVersion":1}`,
		`{"version":1}`,
	} {
		path := deploymentFile(t, raw)
		if _, err := config(path); err == nil {
			t.Errorf("accepted deployment %q", raw)
		}
		if _, err := loadS3(path); err == nil {
			t.Errorf("accepted S3 deployment %q", raw)
		}
	}
	for _, raw := range []string{
		`{"maxRuns":8,"MaxRuns":128}`, `{"MaxRuns":8}`, `{"maxRuns":8,"max\u0052uns":1}`,
		`{"maxRuns":null}`, `{"maxRuns":0}`, `{"retention":null}`, `{"preemptForCritical":null}`,
		`{"retention":{"Runs":"1d"}}`, `{"retention":{"runs":"90d","runs":"1d"}}`,
		`{"queues":{"ci":{"weight":1},"\u0063i":{"weight":2}}}`, `{"queues":{"ci":{"Weight":1}}}`,
		`{"agents":null}`, `{"agents":{"x":null}}`, `{"agents":{"x":{"pool":"build","Disabled":true}}}`,
		`{"oidc":{"clientID":"alias"}}`, "{\"localPool\":\"\xff\"}",
	} {
		if err := readConfig(deploymentFile(t, raw), &serverConfig{}); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`{"Bucket":"test"}`, `{"prefix":null}`, `{"region":"a","region":"b"}`} {
		if _, err := loadS3(deploymentFile(t, raw)); err == nil {
			t.Errorf("accepted S3 config %s", raw)
		}
	}
}

// Stop at policy selection, before serving requests or running a cleanup pass.
type startupLog struct {
	bytes.Buffer
	stop context.CancelFunc
}

func (l *startupLog) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(" mode:")) {
		l.stop()
	}
	return l.Buffer.Write(b)
}

func TestServeBootstrapAndRetention(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "operator")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	start := func(wantErr, wantLog string, args ...string) {
		t.Helper()
		ctx, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		log := &startupLog{stop: stop}
		err := serve(ctx, append([]string{"--db", path}, args...), log)
		if wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("startup %v: expected %q, got %v\n%s", args, wantErr, err, log)
			}
			return
		}
		if err != nil || !strings.Contains(log.String(), wantLog) {
			t.Fatalf("startup %v: %v\n%s", args, err, log)
		}
	}
	const listen = "127.0.0.1:0"
	start("OTLP interval", "", "--listen", listen, "--otlp", "http://localhost:4318", "--otlp-interval", "100ms")
	start("OTLP base URL", "", "--listen", listen, "--otlp", "invalid")
	start("invalid OIDC issuer", "", "--listen", listen, "--config", deploymentFile(t, `{"oidc":{}}`))
	seed := deploymentFile(t, `{"schemaVersion":1,"maxRuns":16,"retention":{"runs":"90d"}}`)
	file := deploymentFile(t, `{"maxRuns":8,"retention":{"runs":"7d"}}`)
	start("", "revision 1 seeded", "--listen", listen, "--config", seed, "--otlp", "http://localhost:4318", "--otlp-interval", "1s")
	start("", "revision 1 restored", "--listen", listen, "--config", file)
	db, err := maintenance.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := admin.Open(ctx, db, admin.Config{})
	if err != nil || s.Config.Settings.MaxRuns != 16 || s.Config.Retention.Runs != "90d" {
		t.Fatalf("unexpected saved configuration: %+v, %v", s.Config, err)
	}

	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	at := time.Now().Add(-30 * 24 * time.Hour).UnixMicro()
	if err := store.Append(ctx, "old", 0, engine.Event{Kind: engine.Started, At: at, Definition: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, "old", 1, engine.Event{Kind: engine.Finished, At: at + 1}); err != nil {
		t.Fatal(err)
	}
	start("use --listen or --project", "", "--config", file)
	start("", "Standalone mode: automatic retention disabled")
	var out bytes.Buffer
	if err := maintenanceCommand(ctx, []string{"prune", "--db", path, "--config", file, "--json"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var plan maintenance.Summary
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil || plan.Applied || plan.Runs != 1 {
		t.Fatalf("expected offline preview to select the surviving run: %s (%v)", out.String(), err)
	}
}

func TestStandaloneRetentionExcludesCoordinator(t *testing.T) {
	ctx := t.Context()
	s := maintenance.Service{Path: filepath.Join(t.TempDir(), "runs.db"), Retention: maintenance.Settings{Runs: "7d"}}
	store, err := history.Open(ctx, s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stop, err := startStandaloneRetention(ctx, store, s, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.Claim("")
	stop()
	if err == nil {
		release()
	}
	if !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("coordinator claim during standalone cleanup: %v", err)
	}
	release, err = store.Claim("")
	if err != nil {
		t.Fatal(err)
	}
	release()
}
