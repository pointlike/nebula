package maintenance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nebula/internal/postgres"
)

// Maintenance targets have existing, trusted parents. Reject aliases before
// locking a store or letting SQLite open the database and its sidecars.
type locations struct {
	db, store, archive string
}

func (l *locations) resolve() error {
	if l.db == "" {
		return errors.New("missing history path")
	}
	if postgres.IsPath(l.db) {
		return errors.New("use PostgreSQL tools (pg_dump and pg_restore) for database backups and restore shared objects separately")
	}
	var paths []string
	for _, p := range []*string{&l.db, &l.store, &l.archive} {
		if *p == "" {
			continue
		}
		if strings.Contains("/"+filepath.ToSlash(*p)+"/", "/../") {
			return errors.New("parent traversal in maintenance path")
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return err
		}
		parent := filepath.Dir(abs)
		real, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return err
		}
		if real != parent {
			return errors.New("symlink in maintenance path")
		}
		for _, other := range paths {
			if within(abs, other) || within(other, abs) {
				return errors.New("maintenance paths must be separate and not nested")
			}
		}
		*p = abs
		paths = append(paths, abs)
	}
	for _, suffix := range sqliteSidecars {
		if l.store == l.db+suffix || l.archive == l.db+suffix {
			return errors.New("maintenance path conflicts with SQLite sidecar")
		}
	}
	return nil
}

func within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && filepath.IsLocal(rel)
}

var sqliteSidecars = []string{"-journal", "-wal", "-shm"}

func requireNew(path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("refusing to overwrite %s: %w", path, os.ErrExist)
}

func regular(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file, not a symlink or special file")
	}
	return info, err
}

func (l *locations) existing() error {
	if err := l.resolve(); err != nil {
		return err
	}
	if _, err := regular(l.db); err != nil {
		return err
	}
	for _, suffix := range sqliteSidecars {
		if _, err := regular(l.db + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if l.store != "" {
		for _, dir := range []string{l.store, filepath.Join(l.store, "sha256")} {
			info, err := os.Lstat(dir)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return errors.New("expected an artifact directory, not a symlink or file")
			}
		}
	}
	return nil
}

func (l locations) newTargets() error {
	if err := requireNew(l.db); err != nil {
		return err
	}
	// A stale WAL or hot rollback journal could change the restored database
	// as soon as SQLite opens it, even when the main file is absent.
	for _, suffix := range sqliteSidecars {
		if err := requireNew(l.db + suffix); err != nil {
			return err
		}
	}
	if l.store != "" {
		return requireNew(l.store)
	}
	return nil
}
