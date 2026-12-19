package maintenance

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nebula/internal/artifact"
	"nebula/internal/postgres"
)

var errStoreBusy = errors.New("artifact collection requires exclusive access")

type storeLockMode int

const (
	sharedStore storeLockMode = iota
	trySharedStore
	exclusiveStore
)

// RegisterArchive binds a PostgreSQL journal to its authoritative store.
// Identical absolute paths on different hosts need not be the same volume.
// Check even after all submissions finish: prior exports must stay readable.
func RegisterArchive(ctx context.Context, path, dir string, remote *artifact.Store) error {
	db, err := Open(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS archive_binding (
		singleton BOOLEAN PRIMARY KEY CHECK(singleton), namespace TEXT NOT NULL)`); err != nil {
		return err
	}
	var namespace string
	switch {
	case remote != nil:
		namespace = remote.Namespace()
	case dir != "":
		key := filepath.Join(dir, "sha256", ".nebula-volume")
		file, err := os.OpenFile(key, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err == nil {
			_, err = file.WriteString(rand.Text())
			if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
				return err
			}
			if err := syncStoreDir(filepath.Dir(key)); err != nil {
				return err
			}
		} else if !os.IsExist(err) {
			return err
		}
		b, err := os.ReadFile(key)
		if err != nil || len(b) < 26 {
			return errors.New("invalid shared archive volume marker")
		}
		namespace = "volume:" + string(b)
	}
	var registered string
	err = db.QueryRowContext(ctx, `SELECT namespace FROM archive_binding WHERE singleton`).Scan(&registered)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if registered != "" && registered != namespace {
		return errors.New("replica artifact store differs from the PostgreSQL journal's registered archive")
	}
	if remote != nil {
		if err := bindRemote(ctx, db, remote, registered == ""); err != nil {
			return fmt.Errorf("S3 archive registration: %w", err)
		}
	}
	if registered == "" && namespace != "" {
		_, err = db.ExecContext(ctx, `INSERT INTO archive_binding VALUES(true,?)`, namespace)
		return err
	}
	return nil
}

// AcquireStore spans production through journal commit, not just file I/O:
// an old cache hit can become a new durable reference without touching disk.
func AcquireStore(dir string) (func(), error) {
	if dir == "" {
		return func() {}, nil
	}
	return lockStore(dir, sharedStore)
}

func WithStoreLock(dir string, exclusive bool, fn func() error) error {
	mode := sharedStore
	if exclusive {
		mode = exclusiveStore
	}
	return withStoreLock(dir, mode, fn)
}

func withStoreLock(dir string, mode storeLockMode, fn func() error) error {
	if dir == "" {
		return fn()
	}
	release, err := lockStore(dir, mode)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// Binding both paths and a random database identity prevents a copied DB,
// a replacement at the same path or an unrelated directory from authorizing
// a sweep. A shared store stays shared even if one of its owners disappears.
func ownerID(ctx context.Context, db *sql.DB, path, dir string) (string, error) {
	var id string
	if err := db.QueryRowContext(ctx, `SELECT id FROM storage_identity`).Scan(&id); err != nil {
		return "", err
	}
	for _, name := range []string{path, dir} {
		abs, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", err
		}
		id += "\x00" + real
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id))), nil
}

const (
	ownerFile  = ".nebula-owner"
	sharedFile = ".nebula-shared"
)

func marker(dir string) (string, error) {
	if _, err := os.Lstat(filepath.Join(dir, sharedFile)); err == nil {
		return "shared", nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	path := filepath.Join(dir, ownerFile)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != 64 {
		return "unknown", nil
	}
	data, err := os.ReadFile(path)
	return string(data), err
}

// RegisterStore is called before the first write by a persistent owner.
// Only an empty or freshly restored store can be adopted. Agents use an
// empty database path: their local receipts are outside the run journal.
func RegisterStore(ctx context.Context, path, dir string, restored bool) error {
	if dir == "" {
		return nil
	}
	base := filepath.Join(dir, "sha256")
	if err := os.MkdirAll(base, 0700); err != nil {
		return err
	}
	return WithStoreLock(dir, false, func() error {
		info, err := os.Lstat(base)
		if err != nil || !info.IsDir() {
			return errors.New("expected a real sha256 directory")
		}
		var id string
		// A coordinator's local cache never owns shared objects.
		if path != "" && !postgres.IsPath(path) {
			db, err := Open(ctx, path)
			if err != nil {
				return err
			}
			defer db.Close()
			id, err = ownerID(ctx, db, path, dir)
			if err != nil {
				return err
			}
		}
		for {
			have, err := marker(base)
			if err != nil || have == "shared" || (id != "" && have == id) {
				return err
			}
			name := sharedFile
			if have == "" && id != "" {
				f, err := os.Open(base)
				if err != nil {
					return err
				}
				_, err = f.Readdirnames(1)
				f.Close()
				if err != nil && err != io.EOF {
					return err
				}
				if restored || err == io.EOF {
					name = ownerFile
				}
			}
			f, err := os.OpenFile(filepath.Join(base, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if os.IsExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if name == ownerFile {
				_, err = f.WriteString(id)
			}
			if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
				return err
			}
			return syncStoreDir(base)
		}
	})
}
