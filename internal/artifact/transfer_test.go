package artifact

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
