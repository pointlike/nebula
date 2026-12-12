package maintenance

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Keep the exact prefix a destination would receive before running out of space.
type archiveSpace []byte

func (space *archiveSpace) Write(p []byte) (int, error) {
	n := copy(*space, p)
	*space = (*space)[n:]
	if n < len(p) {
		return n, syscall.ENOSPC
	}
	return n, nil
}

func TestBackupWriteENOSPC(t *testing.T) {
	ctx := t.Context()
	path, store, file, ref := backupFixture(t)
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	snapshot := path + ".snapshot"
	historySQL(t, db, `VACUUM INTO ?`, snapshot)
	info, err := os.Stat(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	target, objects := filepath.Join(dir, "db"), filepath.Join(dir, "store")
	dbStart := binary.Size(backupHeader{})
	objectStart := dbStart + int(info.Size()) + binary.Size(objectHeader{})
	checksumStart := objectStart + int(ref.Size)
	for _, limit := range []int{dbStart + 1, objectStart + int(ref.Size)/2, checksumStart + 1} {
		prefix := make([]byte, limit)
		space := archiveSpace(prefix)
		if err := pack(ctx, &space, snapshot, store); !errors.Is(err, syscall.ENOSPC) || len(space) != 0 {
			t.Fatalf("write limit %d: remaining=%d, err=%v", limit, len(space), err)
		}
		if err := os.WriteFile(file+".partial", prefix, 0600); err != nil {
			t.Fatal(err)
		}
		if err := Restore(ctx, file+".partial", target, objects); err == nil {
			t.Fatalf("restored incomplete stream of %d bytes", limit)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("partial restore at %d bytes: %v, %v", limit, entries, err)
		}
	}

	if err := Backup(ctx, path, store, file); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, file, target, objects); err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, target, objects, true); err != nil {
		t.Fatal(err)
	}
}

func TestBackupLateArtifactFailure(t *testing.T) {
	ctx := t.Context()
	_, _, path := historyDB(t)
	store, dest := t.TempDir(), t.TempDir()
	file := filepath.Join(dest, "backup")
	// An unreferenced object bypasses journal verification. Its digest is
	// checked only after streaming the snapshot and object into staging.
	const data = "original"
	name := fmt.Sprintf("sha256/%x.tar", sha256.Sum256([]byte(data)))
	putObject(t, store, name, "damaged!", time.Now())
	if err := Backup(ctx, path, store, file); err == nil {
		t.Fatal("published backup with corrupt unreferenced object")
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
		t.Fatalf("left partial backup: %v, %v", entries, err)
	}
	putObject(t, store, name, data, time.Now())
	if err := Backup(ctx, path, store, file); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(dest, "store")
	if err := Restore(ctx, file, filepath.Join(dest, "db"), restored); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(restored, name)); err != nil || string(got) != data {
		t.Fatalf("missing repaired object after retry: %q, %v", got, err)
	}
}
