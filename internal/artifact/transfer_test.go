package artifact

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractWithoutDirectoryHeaders(t *testing.T) {
	var data bytes.Buffer
	tw := tar.NewWriter(&data)
	for _, name := range []string{"a/b/x", "a/b/y", "a/z", "a/b/x"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(name))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := extract(&data, root); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate file: got %v, want ErrExist", err)
	}
	for _, name := range []string{"a/b/x", "a/b/y", "a/z"} {
		if got, err := root.ReadFile(filepath.FromSlash(name)); err != nil || string(got) != name {
			t.Fatalf("%s = %q: %v", name, got, err)
		}
	}
}

func TestMissingParentCannotEscapeRoot(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var data bytes.Buffer
	tw := tar.NewWriter(&data)
	if err := tw.WriteHeader(&tar.Header{Name: "link/missing/file", Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := extract(&data, root); err == nil {
		t.Fatal("followed a link outside the workspace")
	}
	if _, err := os.Stat(filepath.Join(outside, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created an external directory: %v", err)
	}
}

func TestTransferRequiresExactDigestAndLength(t *testing.T) {
	ctx := context.Background()
	src, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dst, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "test"), []byte("exact"), 0600); err != nil {
		t.Fatal(err)
	}
	ref, err := src.Snapshot(ctx, tree, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if err := dst.Receive(ctx, ref, strings.NewReader(strings.Repeat("x", int(ref.Size)))); err == nil {
		t.Fatal("corrupt transfer was accepted")
	}
	if err := dst.Verify(ctx, ref); err == nil {
		t.Fatal("unexpected object after failed transfer")
	}
	in, err := src.Archive(ref.Digest)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := dst.Receive(ctx, ref, in); err != nil {
		t.Fatal(err)
	}
	if err := dst.Verify(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Archive("sha256:../../etc/passwd"); err == nil {
		t.Fatal("invalid digest")
	}
}
