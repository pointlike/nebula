//go:build unix

package extension

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestCheckOnlyLooksUpPrograms(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv("MARKER", marker)
	const script = "#!/bin/sh\necho called > \"$MARKER\"\n"
	dir := bundleDir(t, example)
	b := mustLoad(t, dir)
	if err := b.Check(); err == nil {
		t.Error("missing PATH tool reported available")
	}
	write(t, bin, "python3", script, 0700)
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	local := bundleDir(t, strings.Replace(example, "python3", "./bin/tool", 1))
	if err := mustLoad(t, local).Check(); err == nil {
		t.Fatal("accepted missing bundle program")
	}
	write(t, local, "bin/tool", script, 0600)
	before := mustLoad(t, local)
	if err := os.Chmod(filepath.Join(local, "bin/tool"), 0710); err != nil {
		t.Fatal(err)
	}
	after := mustLoad(t, local)
	if err := os.RemoveAll(local); err != nil {
		t.Fatal(err)
	}
	if before.Descriptor().Digest == after.Descriptor().Digest || before.Check() == nil {
		t.Fatal("executable bit not pinned")
	}
	if err := after.Check(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := after.Materialize(dest); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dest, "bin/tool")); err != nil || info.Mode()&0111 != 0110 {
		t.Fatalf("executable bits lost: %v, %v", info, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("program ran during static checks: %v", err)
	}
}

func TestRejectLinksAndSpecialEntries(t *testing.T) {
	source := bundleDir(t, example)
	for _, name := range []string{"extension.json", ".link", "nested/link"} {
		dir := bundleDir(t, example)
		link := filepath.Join(dir, name)
		if name == "extension.json" {
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(source, "extension.json"), link); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil {
			t.Errorf("followed symlink %q", name)
		}
	}
	rootLink := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(source, rootLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(rootLink + "/"); err == nil {
		t.Error("followed source root symlink")
	}
	destLink := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), destLink); err != nil {
		t.Fatal(err)
	}
	if err := mustLoad(t, source).Materialize(destLink); err == nil {
		t.Error("followed destination root symlink")
	}
	if err := os.Symlink("extension.json", filepath.Join(source, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(source); err == nil {
		t.Error("accepted a symlink with an in-bundle target")
	}
	dir := bundleDir(t, example)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("accepted FIFO")
	}
	dir = bundleDir(t, example)
	write(t, dir, `..\escape`, "", 0600)
	if _, err := Load(dir); err == nil {
		t.Error("accepted ambiguous path")
	}
}
