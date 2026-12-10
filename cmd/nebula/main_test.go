package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
)

func TestManifest(t *testing.T) {
	const content = "one\ntwo"
	path := filepath.Join(t.TempDir(), "sample.txt")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	const example = "../../examples/manifest.ts"
	var out, logs bytes.Buffer
	if err := run(t.Context(), []string{"run", example}, &out, &logs); err == nil || !strings.Contains(err.Error(), "readText") {
		t.Fatalf("without file grant: %v", err)
	}
	err := run(t.Context(), []string{"run", "--file", path, "--input", `{"label":"test"}`, example}, &out, &logs)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"label":"test","digest":"%x","lines":2}`, sha256.Sum256([]byte(content)))
	if strings.TrimSpace(out.String()) != want || logs.String() != "test: 2 lines\n" {
		t.Fatalf("stdout = %q, logs = %q", out.String(), logs.String())
	}
}

func TestNamedRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "text")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, logs bytes.Buffer
	invoke := func(action string, flags ...string) error {
		out.Reset()
		logs.Reset()
		args := []string{action, "--db", filepath.Join(dir, "runs.db"), "--id", "sample"}
		if action != "inspect" {
			args = append(args, "--file", path)
			args = append(args, flags...)
			args = append(args, "../../examples/manifest.ts")
		}
		return run(t.Context(), args, &out, &logs)
	}
	if err := invoke("run"); err != nil {
		t.Fatal(err)
	}
	want := out.String()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := invoke("resume", "--input", `{"label":"changed"}`); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("expected input mismatch, got %v", err)
	}
	if err := invoke("resume"); err != nil || out.String() != want || logs.Len() != 0 {
		t.Fatalf("resume: %v, result = %q, logs = %q", err, out.String(), logs.String())
	}
	if err := invoke("inspect"); err != nil {
		t.Fatal(err)
	}
	var trace engine.Trace
	if err := json.Unmarshal(out.Bytes(), &trace); err != nil || trace.Status != "passed" || len(trace.Nodes) != 6 {
		t.Fatalf("inspect: %v, result = %s", err, out.String())
	}
}
