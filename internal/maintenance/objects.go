package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nebula/internal/artifact"
)

const (
	objectArtifacts = iota
	objectCache
	objectTemporary
)

const objectBatch = 128

type objectSweep struct {
	db         *sql.DB
	cutoff     time.Time
	categories []Category
	stale      []any
	marks      []any
}

type staleObject struct {
	category int
	key      string // Full digest for artifacts; store-relative path otherwise.
	bytes    int64
}

// The caller excludes store writers during apply. Finish marking before unlinking
// anything: directory order is arbitrary, and removing files during readdir
// can also skip entries. Only stale candidates need space in SQLite's temp DB.
func sweepObjects(ctx context.Context, db *sql.DB, dir string, cutoff time.Time, apply bool) ([]Category, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected an artifact directory, got %q", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	s := objectSweep{
		db: db, cutoff: cutoff,
		categories: []Category{
			objectArtifacts: {Name: "Artifacts"},
			objectCache:     {Name: "Cache"},
			objectTemporary: {Name: "Temporary"},
		},
	}
	if !cutoff.IsZero() {
		if _, err := db.ExecContext(ctx, `CREATE TEMP TABLE stale_objects(category, key, bytes)`); err != nil {
			return nil, err
		}
		defer db.ExecContext(context.WithoutCancel(ctx), `DROP TABLE temp.stale_objects`)
	}
	if err := s.scan(ctx, root); err != nil {
		return nil, err
	}
	if !cutoff.IsZero() {
		// If a new reference interrupts collection, report completed removals.
		err = s.collect(ctx, root, apply)
	}
	return s.categories, err
}

func (s *objectSweep) record(ctx context.Context, category int, key string, bytes int64, modified time.Time) error {
	s.categories[category].Bytes += bytes
	if s.cutoff.IsZero() || !modified.Before(s.cutoff) {
		return nil
	}
	s.stale = append(s.stale, category, key, bytes)
	if len(s.stale) == 3*objectBatch {
		return s.flush(ctx)
	}
	return nil
}

func (s *objectSweep) flush(ctx context.Context) error {
	if n := len(s.stale) / 3; n > 0 {
		query := `INSERT INTO temp.stale_objects VALUES(?,?,?)` + strings.Repeat(",(?,?,?)", n-1)
		if _, err := s.db.ExecContext(ctx, query, s.stale...); err != nil {
			return err
		}
		s.stale = s.stale[:0]
	}
	if n := len(s.marks); n > 0 {
		query := `INSERT OR IGNORE INTO temp.live_objects(digest) VALUES(?)` + strings.Repeat(",(?)", n-1)
		if _, err := s.db.ExecContext(ctx, query, s.marks...); err != nil {
			return err
		}
		s.marks = s.marks[:0]
	}
	return nil
}

func (s *objectSweep) collect(ctx context.Context, root *os.Root, apply bool) error {
	if err := s.flush(ctx); err != nil {
		return err
	}
	// Exhaust each page before removeObject reuses the only connection.
	const query = `SELECT rowid, category, key, bytes FROM temp.stale_objects AS s
		WHERE rowid > ? AND (category <> ? OR NOT EXISTS (SELECT 1 FROM temp.live_objects AS l WHERE l.digest = s.key))
		ORDER BY rowid LIMIT ?`
	var after int64
	var page [objectBatch]staleObject
	for {
		rows, err := s.db.QueryContext(ctx, query, after, objectArtifacts, len(page))
		if err != nil {
			return err
		}
		n := 0
		for rows.Next() {
			obj := &page[n]
			if err := rows.Scan(&after, &obj.category, &obj.key, &obj.bytes); err != nil {
				rows.Close()
				return err
			}
			n++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, obj := range page[:n] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if apply {
				removed, err := obj.remove(ctx, s.db, root)
				if err != nil {
					return err
				}
				if !removed {
					continue
				}
			}
			s.categories[obj.category].Reclaimable += obj.bytes
		}
		if n < len(page) {
			return nil
		}
	}
}

func (obj staleObject) remove(ctx context.Context, db *sql.DB, root *os.Root) (bool, error) {
	if obj.category == objectArtifacts {
		path := filepath.Join("sha256", strings.TrimPrefix(obj.key, "sha256:")+".tar")
		return removeObject(ctx, db, obj.key, func() error { return root.Remove(path) })
	}
	if strings.HasPrefix(obj.key, "work-") {
		return true, removeWork(ctx, root, obj.key, workMarker)
	}
	return true, root.Remove(obj.key)
}

func (s *objectSweep) scan(ctx context.Context, root *os.Root) error {
	return readObjectDir(ctx, root, ".", func(info os.FileInfo) error {
		if !info.IsDir() {
			return nil
		}
		switch info.Name() {
		case "sha256":
			return s.scanArchives(ctx, root)
		case "cache":
			return readObjectDir(ctx, root, "cache", func(shard os.FileInfo) error {
				if !shard.IsDir() || !lowerHex(shard.Name(), 2) {
					return nil
				}
				return s.scanShard(ctx, root, shard.Name())
			})
		}
		if tempName(info.Name(), "work-") {
			err := s.scanWork(ctx, root, info)
			// No marker, or the runner removed the workspace during a report.
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		return nil
	})
}

func (s *objectSweep) scanArchives(ctx context.Context, root *os.Root) error {
	return readObjectDir(ctx, root, "sha256", func(file os.FileInfo) error {
		if !file.Mode().IsRegular() {
			return nil
		}
		name := file.Name()
		if sum, ok := strings.CutSuffix(name, ".tar"); ok && lowerHex(sum, 64) {
			return s.record(ctx, objectArtifacts, "sha256:"+sum, file.Size(), file.ModTime())
		}
		if tempName(name, ".snapshot-") || tempName(name, ".receive-") {
			return s.record(ctx, objectTemporary, filepath.Join("sha256", name), file.Size(), file.ModTime())
		}
		return nil
	})
}

func (s *objectSweep) scanShard(ctx context.Context, root *os.Root, shard string) error {
	dir := filepath.Join("cache", shard)
	return readObjectDir(ctx, root, dir, func(file os.FileInfo) error {
		if !file.Mode().IsRegular() {
			return nil
		}
		path := filepath.Join(dir, file.Name())
		if tempName(file.Name(), ".entry-") {
			return s.record(ctx, objectTemporary, path, file.Size(), file.ModTime())
		}
		key, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !strings.HasPrefix(key, shard) || !lowerHex(key, 64) {
			return nil
		}
		if !s.cutoff.IsZero() && !file.ModTime().Before(s.cutoff) {
			if err := s.markCache(ctx, root, path, key); err != nil {
				return err
			}
		}
		return s.record(ctx, objectCache, path, file.Size(), file.ModTime())
	})
}

// local.publish writes a small, fixed-shape entry. Broken mappings are cache
// misses; a read error, on the other hand, must not silently lose a mark.
func (s *objectSweep) markCache(ctx context.Context, root *os.Root, path, key string) error {
	f, err := root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	const limit = 4096
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	var entry struct {
		Key    string       `json:"key"`
		Output artifact.Ref `json:"output"`
	}
	if len(data) > limit || json.Unmarshal(data, &entry) != nil || entry.Key != "sha256:"+key {
		return nil
	}
	ref := entry.Output
	sum, ok := strings.CutPrefix(ref.Digest, "sha256:")
	if !ok || !lowerHex(sum, 64) || ref.Kind != "tree" || ref.Size < 0 {
		return nil
	}
	s.marks = append(s.marks, ref.Digest)
	if len(s.marks) == objectBatch {
		return s.flush(ctx)
	}
	return nil
}

func lowerHex(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func tempName(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok || suffix == "" {
		return false
	}
	for i := range len(suffix) {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

// Readdir returns Lstat information. Only descend into actual directories.
func readObjectDir(ctx context.Context, root *os.Root, path string, visit func(os.FileInfo) error) error {
	f, err := root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		entries, err := f.Readdir(256)
		if err == io.EOF {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		for _, info := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := visit(info); err != nil {
				return err
			}
		}
	}
}

const workMarker = ".nebula-work"

func markedWork(dir *os.Root) (bool, error) {
	marker, err := dir.Lstat(workMarker)
	if err != nil {
		return false, err
	}
	return marker.Mode().IsRegular() && marker.Size() == 0, nil
}

func (s *objectSweep) scanWork(ctx context.Context, root *os.Root, info os.FileInfo) error {
	dir, err := root.OpenRoot(info.Name())
	if err != nil {
		return err
	}
	defer dir.Close()
	if ok, err := markedWork(dir); err != nil || !ok {
		return err
	}

	// Writing a nested output need not change the workspace directory mtime.
	newest := info.ModTime()
	var bytes int64
	var visit func(string) error
	visit = func(path string) error {
		return readObjectDir(ctx, dir, path, func(file os.FileInfo) error {
			if file.ModTime().After(newest) {
				newest = file.ModTime()
			}
			if file.IsDir() {
				return visit(filepath.Join(path, file.Name()))
			}
			if file.Mode().IsRegular() {
				bytes += file.Size()
			}
			return nil
		})
	}
	if err := visit("."); err != nil {
		return err
	}
	return s.record(ctx, objectTemporary, info.Name(), bytes, newest)
}

// Keep the marker until all other entries are gone so an interrupted cleanup
// can be retried. Reopen after each batch; only unlink symlinks themselves.
func removeWork(ctx context.Context, parent *os.Root, name, marker string) error {
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	if marker != "" {
		ok, err := markedWork(dir)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workspace marker changed in %q", name)
		}
	}
	for {
		f, err := dir.Open(".")
		if err != nil {
			return err
		}
		entries, err := f.ReadDir(256)
		f.Close()
		if err != nil && err != io.EOF {
			return err
		}
		empty := true
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.Name() == marker {
				continue
			}
			empty = false
			if entry.IsDir() {
				err = removeWork(ctx, dir, entry.Name(), "")
			} else {
				err = dir.Remove(entry.Name())
			}
			if err != nil {
				return err
			}
		}
		if empty {
			break
		}
	}
	if marker != "" {
		if err := dir.Remove(marker); err != nil {
			return err
		}
	}
	return parent.Remove(name)
}
