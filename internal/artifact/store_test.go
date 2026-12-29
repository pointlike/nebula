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

func TestSnapshotDirContents(t *testing.T) {
	ctx := t.Context()
	store, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	const name = "group/..notes β"
	dir := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Join(dir, "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte("selected"), 0755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(root, "group", "other")
	if err := os.WriteFile(sibling, []byte("unselected"), 0644); err != nil {
		t.Fatal(err)
	}
	check := func(selection, source string) artifact.Ref {
		t.Helper()
		want, err := store.Snapshot(ctx, source, []string{"."})
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.SnapshotDir(ctx, root, selection)
		if err != nil || got != want {
			t.Fatalf("SnapshotDir(%q) = %v, %v; want %v", selection, got, err, want)
		}
		return got
	}
	check(".", root)
	ref := check(name, dir)
	if err := os.WriteFile(sibling, []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := store.SnapshotDir(ctx, root, name); err != nil || got != ref {
		t.Fatalf("sibling affected snapshot: %v, %v; want %v", got, err, ref)
	}
	dest := filepath.Join(t.TempDir(), "work")
	if err := store.Materialize(ctx, ref.Digest, dest); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "run")); err != nil || string(got) != "selected" {
		t.Fatalf("run = %q, %v", got, err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 2 || entries[0].Name() != "empty" {
		t.Fatalf("unexpected tree root: %v, %v", entries, err)
	}
}

func TestSnapshotDirRejectsInvalidSelections(t *testing.T) {
	root := t.TempDir()
	store, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"", "/abs", "../other", "x/..", "./x", "x/./y", "x//y", "x/",
		`x\y`, `\\host\share`, "C:/dir", "d:dir", "pkg/name:stream", "x\x00y", "\xff",
	} {
		if _, err := store.SnapshotDir(t.Context(), root, name); !errors.Is(err, artifact.ErrInvalidSnapshotPath) {
			t.Errorf("SnapshotDir(%q) = %v; want invalid path", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"file", "missing"} {
		if _, err := store.SnapshotDir(t.Context(), root, name); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestSnapshotDirKeepsStoreOutsideGrant(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "app"), 0755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	store, err := artifact.Open(filepath.Join(alias, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".", "app", "objects", "objects/sha256"} {
		if _, err := store.SnapshotDir(t.Context(), root, name); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("SnapshotDir(%q) = %v; want store outside read root", name, err)
		}
	}
}

func TestSnapshotDirRejectsSymlinks(t *testing.T) {
	store, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real", "child"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alias", "alias/child", "escape"} {
		if _, err := store.SnapshotDir(t.Context(), root, name); err == nil {
			t.Errorf("followed symlink in %q", name)
		}
	}
	if _, err := store.SnapshotDir(t.Context(), filepath.Join(root, "alias"), "child"); err == nil {
		t.Fatal("followed a symlink at the read root")
	}
	if err := os.Symlink("child", filepath.Join(root, "real", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SnapshotDir(t.Context(), root, "real"); err == nil {
		t.Fatal("accepted a symlink inside the selected tree")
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
