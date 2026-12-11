package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func objectDB(t *testing.T, live ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TEMP TABLE live_objects(digest TEXT PRIMARY KEY) WITHOUT ROWID;
		CREATE TABLE storage_identity AS SELECT 0 AS object_epoch`); err != nil {
		t.Fatal(err)
	}
	if err := guardObjects(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for _, digest := range live {
		if _, err := db.Exec(`INSERT INTO live_objects VALUES(?)`, digest); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func putObject(t *testing.T, dir, name, data string, when time.Time) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func checkObjects(t *testing.T, dir string, present bool, names ...string) {
	t.Helper()
	for _, name := range names {
		_, err := os.Lstat(filepath.Join(dir, name))
		if present && err != nil || !present && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: want present=%t, Lstat error: %v", name, present, err)
		}
	}
}

func TestSweepObjectsCacheAndHistory(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	cutoff := time.Now().Truncate(time.Second)
	old := cutoff.Add(-time.Second)
	sum := func(c string) string { return strings.Repeat(c, 64) }
	archive := func(c string) string { return "sha256/" + sum(c) + ".tar" }
	index := func(c string) string { return "cache/" + c + c + "/" + sum(c) + ".json" }
	entry := func(k, out string) string {
		return fmt.Sprintf(`{"key":"sha256:%s","output":{"kind":"tree","digest":"sha256:%s","size":1}}`, sum(k), sum(out))
	}
	for _, c := range []string{"a", "b", "c", "d"} {
		putObject(t, dir, archive(c), c, old)
	}
	putObject(t, dir, archive("e"), "e", cutoff)
	putObject(t, dir, index("1"), entry("1", "b"), cutoff)
	putObject(t, dir, index("2"), entry("2", "c"), old)
	putObject(t, dir, index("3"), entry("3", "d")+"!", cutoff)
	putObject(t, dir, index("4"), entry("5", "d"), cutoff)
	putObject(t, dir, index("5"), strings.Replace(entry("5", "d"), "tree", "blob", 1), cutoff)
	putObject(t, dir, index("6"), "{", old)
	putObject(t, dir, index("7"), entry("7", "b"), cutoff)
	putObject(t, dir, "sha256/.snapshot-11", "abc", old)
	putObject(t, dir, "sha256/.receive-2", "de", old)
	putObject(t, dir, "cache/ff/.entry-90", "f", old)
	putObject(t, dir, "cache/ff/.entry-91", "g", cutoff)
	keep := []string{archive("a"), archive("b"), archive("e"), index("1"), index("3"), index("4"), index("5"), index("7"), "cache/ff/.entry-91"}
	drop := []string{archive("c"), archive("d"), index("2"), index("6"), "sha256/.snapshot-11", "sha256/.receive-2", "cache/ff/.entry-90"}

	n := int64(len(entry("1", "b")))
	want := []Category{{Name: "Artifacts", Bytes: 5}, {Name: "Cache", Bytes: 6*n + 2}, {Name: "Temporary", Bytes: 7}}
	got, err := sweepObjects(ctx, nil, dir, time.Time{}, true)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("report: got %+v, %v; want %+v", got, err, want)
	}
	want[0].Reclaimable, want[1].Reclaimable, want[2].Reclaimable = 2, n+1, 6
	db := objectDB(t, "sha256:"+sum("a"))
	for _, apply := range []bool{false, true} {
		got, err := sweepObjects(ctx, db, dir, cutoff, apply)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("apply=%t: got %+v, %v; want %+v", apply, got, err, want)
		}
		checkObjects(t, dir, true, keep...)
		checkObjects(t, dir, !apply, drop...)
	}
	for i := range want {
		want[i].Bytes -= want[i].Reclaimable
		want[i].Reclaimable = 0
	}
	got, err = sweepObjects(ctx, db, dir, cutoff, true)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("retry: got %+v, %v; want %+v", got, err, want)
	}
}

func TestSweepObjectsOnlyKnownPaths(t *testing.T) {
	dir := t.TempDir()
	cutoff := time.Now().Add(time.Hour)
	key := strings.Repeat("a", 64)
	keep := []string{
		"sha256/.nebula-owner", "sha256/.nebula-shared", "sha256/.snapshot-notes", "sha256/.entry-1",
		"sha256/" + strings.ToUpper(key) + ".tar", "sha256/" + key + ".tar.tmp", "sha256/f.tar",
		"sha256/" + strings.Repeat("b", 64) + ".tar/child", "receipts/1.json", "agent.db", ".receive-1",
		"cache/ab/" + key + ".json", "cache/aa/bad.json", "cache/zz/.entry-1", "cache/aa/.entry-",
		"work-1/unmarked", "work-2/.nebula-work", "work-3/.nebula-work/child",
	}
	for _, name := range keep {
		putObject(t, dir, name, "keep", time.Now())
	}
	putObject(t, dir, "work-backup/.nebula-work", "", time.Now())
	got, err := sweepObjects(t.Context(), objectDB(t), dir, cutoff, true)
	if err != nil || !slices.Equal(got, []Category{{Name: "Artifacts"}, {Name: "Cache"}, {Name: "Temporary"}}) {
		t.Fatalf("unexpected objects: %+v, %v", got, err)
	}
	checkObjects(t, dir, true, keep...)
	checkObjects(t, dir, true, "work-backup/.nebula-work")
}

func TestSweepObjectsMarkedWorkAndLinks(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(time.Hour)
	putObject(t, dir, "work-1/.nebula-work", "", now)
	putObject(t, dir, "work-2/.nebula-work", "", now)
	putObject(t, dir, "work-2/workspace/output", "new", cutoff)
	putObject(t, dir, "work-3/private", "keep", now)
	putObject(t, dir, "other/.nebula-work", "", now)
	putObject(t, dir, "other/.entry-1", "keep", now)
	putObject(t, dir, "other/.snapshot-1", "keep", now)
	for i := range 300 {
		putObject(t, dir, fmt.Sprintf("work-1/workspace/%d", i), "a", now)
		putObject(t, dir, fmt.Sprintf("cache/ab/.entry-%d", i), "bc", now)
	}
	links := map[string]string{
		"work-1/link":         "../other",
		"work-3/.nebula-work": "../other/.nebula-work",
		"work-4":              "other",
		"sha256":              "other",
		"cache/aa":            "../other",
		"cache/ab/.entry-301": "../../other/.entry-1",
	}
	for name, target := range links {
		if err := os.Symlink(filepath.FromSlash(target), filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	got, err := sweepObjects(t.Context(), objectDB(t), dir, cutoff, true)
	want := []Category{{Name: "Artifacts"}, {Name: "Cache"}, {Name: "Temporary", Bytes: 903, Reclaimable: 900}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	checkObjects(t, dir, false, "work-1", "cache/ab/.entry-0", "cache/ab/.entry-299")
	checkObjects(t, dir, true, "other/.entry-1", "other/.snapshot-1", "other/.nebula-work",
		"work-2/workspace/output", "work-3/private", "work-4", "cache/ab/.entry-301")
}

func TestSweepObjectsFailsClosed(t *testing.T) {
	dir, db := t.TempDir(), objectDB(t)
	now := time.Now()
	path := "sha256/" + strings.Repeat("a", 64) + ".tar"
	putObject(t, dir, path, "archive", now.Add(-time.Hour))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := sweepObjects(ctx, db, dir, now, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	if _, err := db.Exec(`UPDATE sweep_epoch SET version = version - 1`); err != nil {
		t.Fatal(err)
	}
	got, err := sweepObjects(t.Context(), db, dir, now, true)
	if !errors.Is(err, errRootsChanged) || len(got) == 0 || got[0].Reclaimable != 0 {
		t.Fatalf("expected revalidation to stop removal: %+v, %v", got, err)
	}
	if _, err := db.Exec(`DROP TABLE temp.live_objects`); err != nil {
		t.Fatal(err)
	}
	if _, err := sweepObjects(t.Context(), db, dir, now, true); err == nil {
		t.Fatal("sweep without marks succeeded")
	}
	checkObjects(t, dir, true, path)
}
