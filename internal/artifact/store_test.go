package artifact_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
)

func TestSnapshotIdentityAndPrivateCopies(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(filepath.Join(src, "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(src, "note")
	if err := os.WriteFile(file, []byte("first"), 0644); err != nil {
		t.Fatal(err)
	}
	store, err := artifact.Open(filepath.Join(base, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(paths ...string) artifact.Ref {
		t.Helper()
		ref, err := store.Snapshot(ctx, src, paths)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	original := snapshot("note", "empty")
	if err := os.Chtimes(file, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if again := snapshot("empty", "note"); again != original {
		t.Fatalf("timestamp or selection order changed identity: %v vs %v", original, again)
	}
	if err := os.WriteFile(file, []byte("other"), 0644); err != nil {
		t.Fatal(err)
	}
	if snapshot(".").Digest == original.Digest {
		t.Fatal("snapshot ignored changed file contents")
	}
	for _, name := range []string{"left", "right"} {
		dest := filepath.Join(base, name)
		if err := store.Materialize(ctx, original.Digest, dest); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(filepath.Join(dest, "empty")); err != nil || !info.IsDir() {
			t.Fatalf("missing empty directory: %v", err)
		}
		note := filepath.Join(dest, "note")
		if got, err := os.ReadFile(note); err != nil || string(got) != "first" {
			t.Fatalf("private copy = %q: %v", got, err)
		}
		if err := os.WriteFile(note, []byte("modified"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := store.Materialize(ctx, original.Digest, dest); !errors.Is(err, os.ErrExist) {
			t.Fatalf("overwrote existing destination: %v", err)
		}
	}
}

func TestCorruptObjectNeverBecomesAWorkspace(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	store, err := artifact.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "payload"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	ref, err := store.Snapshot(ctx, src, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(base, "sha256", strings.TrimPrefix(ref.Digest, "sha256:")+".tar")
	data, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	data[512] ^= 1 // change the first payload byte, keeping header and size intact
	if err := os.WriteFile(object, data, 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(base, "work")
	if err := store.Materialize(ctx, ref.Digest, dest); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("expected digest error, got %v", err)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupted workspace retained: %v", err)
	}
}

func TestInvalidSelections(t *testing.T) {
	for _, paths := range [][]string{{"../outside"}, {"/absolute"}, {"bin", "bin/hello"}, {"x", "x"}, {".", "a"}} {
		if err := artifact.Validate(paths); err == nil {
			t.Errorf("allowed selection %q", paths)
		}
	}
}
