package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/history"
)

func backupStep(results []engine.Result) (engine.Turn, error) {
	if results == nil {
		return engine.Turn{
			Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "source", Handler: "snapshot"}}},
			Commands: []engine.Command{{ID: 1, Input: json.RawMessage(`null`)}},
		}, nil
	}
	if results[0].Invocation == 1 {
		return engine.Turn{
			Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 2, Kind: "signal", Name: "approve"}}},
			Commands: []engine.Command{{ID: 2, Input: json.RawMessage(`{"key":"build","timeoutMs":3600000}`)}},
		}, nil
	}
	return engine.Turn{Output: results[0].Output}, nil
}

func backupFixture(t *testing.T) (path, store, file string, ref artifact.Ref) {
	t.Helper()
	ctx, dir := t.Context(), t.TempDir()
	path, store, file = filepath.Join(dir, "live.db"), filepath.Join(dir, "store"), filepath.Join(dir, "backup")
	live, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { live.Close() })
	s, err := artifact.Open(store)
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "input"), bytes.Repeat([]byte("build"), 70000), 0600); err != nil {
		t.Fatal(err)
	}
	ref, err = s.Snapshot(ctx, source, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	run := engine.Run{
		ID: "job", Definition: "code\x00local-v1\x00" + store, History: live, Private: true,
		ResumeKey: "profile", ResumeData: func() ([]byte, error) { return []byte("private resume state"), nil },
		Steps: engine.Registry{"snapshot": engine.Step(func(context.Context, any) (artifact.Ref, error) { return ref, nil })},
	}
	var waiting *engine.WaitingError
	if _, err := run.Execute(ctx, backupStep); !errors.As(err, &waiting) {
		t.Fatalf("expected suspension: %v", err)
	}
	_, err = live.SendSignal(ctx, history.Signal{Run: "job", Name: "approve", Key: "build", ID: "ok", Data: []byte(`"secret"`)})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestBackupRestoresLiveWALAndResumes(t *testing.T) {
	ctx := t.Context()
	path, store, file, ref := backupFixture(t)
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatal("expected live WAL", err)
	}
	for _, name := range []string{"sha256/.nebula-owner", "sha256/.nebula-shared", "sha256/.receive-1", "cache/file", "receipts/1.json", "work-1/tmp"} {
		path := filepath.Join(store, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("ignored"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Backup(ctx, path, store, file); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("expected private backup", err)
	}
	if err := Backup(ctx, path, store, file); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwriting backup: %v", err)
	}
	other, copyStore := path+".copy", store+".copy"
	if err := Restore(ctx, file, other, copyStore); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{copyStore, filepath.Join(copyStore, "sha256")} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Fatalf("unexpected restored contents in %s: %v %v", dir, entries, err)
		}
	}
	objects, err := artifact.Open(copyStore)
	if err != nil {
		t.Fatal(err)
	}
	if err := objects.Verify(ctx, ref); err != nil {
		t.Fatal(err)
	}
	db, err := history.Open(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	wake, err := db.NextWake(ctx, "profile")
	if err != nil || wake.ID != "job" || string(wake.Metadata) != "private resume state" {
		t.Fatalf("missing recovery metadata: %v", err)
	}
	run := engine.Run{ID: "job", Definition: "changed grant", History: db, Resume: true, ExpectedVersion: wake.Version}
	if _, err := run.Execute(ctx, backupStep); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed grant allowed: %v", err)
	}
	run.Definition = "code\x00local-v1\x00" + store
	out, err := run.Execute(ctx, backupStep)
	if err != nil || string(out) != `{"status":"received","data":"secret"}` {
		t.Fatalf("failed to resume without repeating step: %v", err)
	}
	if err := Check(ctx, other, copyStore, true); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRejectsDamagedBackupBeforePublishing(t *testing.T) {
	ctx := t.Context()
	path, store, file, _ := backupFixture(t)
	if err := Backup(ctx, path, store, file); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 100, len(b) - 100, len(b) - 1, -1} {
		damaged := bytes.Clone(b)
		if i >= 0 {
			damaged[i] ^= 0x80
		} else {
			damaged = damaged[:len(damaged)-1]
		}
		if err := os.WriteFile(file, damaged, 0600); err != nil {
			t.Fatal(err)
		}
		dst := t.TempDir()
		if err := Restore(ctx, file, filepath.Join(dst, "db"), filepath.Join(dst, "objects")); err == nil {
			t.Fatalf("accepted damage at %d", i)
		}
		if entries, err := os.ReadDir(dst); err != nil || len(entries) != 0 {
			t.Fatalf("left partial restore: %v %v", entries, err)
		}
	}
}

func TestBackupPathsAndDBOnlyRestore(t *testing.T) {
	ctx := t.Context()
	path, store, file, ref := backupFixture(t)
	if err := Backup(ctx, path, "", file); err != nil {
		t.Fatal(err)
	}
	other := path + ".restored"
	if err := Restore(ctx, file, other, ""); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, file, path, ""); !errors.Is(err, os.ErrExist) {
		t.Fatalf("restore over live DB: %v", err)
	}
	if err := Restore(ctx, file, other+"2", store+".new"); err == nil {
		t.Fatal("claimed to restore a store from a database-only backup")
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if err := os.WriteFile(other+"3"+suffix, []byte("existing"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Restore(ctx, file, other+"3", ""); !errors.Is(err, os.ErrExist) {
			t.Fatalf("restore over stale %s: %v", suffix, err)
		}
		if err := os.Remove(other + "3" + suffix); err != nil {
			t.Fatal(err)
		}
	}
	alias := store + ".alias"
	if err := os.Symlink(store, alias); err != nil {
		t.Skip(err)
	}
	for _, dest := range []string{filepath.Join(store, "nested"), filepath.Join(alias, "nested"), path + "-journal", store + "/../escape"} {
		if err := Backup(ctx, path, store, dest); err == nil {
			t.Fatalf("accepted unsafe destination %s", dest)
		}
	}
	if err := os.Symlink(file, file+".link"); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, file+".link", other+"4", ""); err == nil {
		t.Fatal("followed backup symlink")
	}
	obj := filepath.Join(store, "sha256", strings.TrimPrefix(ref.Digest, "sha256:")+".tar")
	if err := os.Rename(obj, obj+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(obj+".original", obj); err != nil {
		t.Fatal(err)
	}
	if err := Backup(ctx, path, store, file+"2"); err == nil {
		t.Fatal("followed artifact symlink")
	}
}
