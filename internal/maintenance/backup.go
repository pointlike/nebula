package maintenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Big-endian header + database, then zero or more (objectHeader, content)
// pairs, then SHA-256 of everything preceding it. No archive-supplied paths,
// compression, indexes or counts to trust. Checksums are not authentication.
const backupMagic = "nebula-backup-v1"

type backupHeader struct {
	Magic     [len(backupMagic)]byte
	Artifacts uint8
	DBSize    int64
}

// Backup creates a new, private file. Take the SQLite snapshot before walking
// the store: an object is durably published before its reference can commit.
// The shared store lock prevents collection until copying finishes.
func Backup(ctx context.Context, path, artifacts, destination string) error {
	l := locations{path, artifacts, destination}
	if destination == "" {
		return errors.New("missing backup destination")
	}
	if err := l.existing(); err != nil {
		return err
	}
	if err := requireNew(l.archive); err != nil {
		return err
	}
	dir := filepath.Dir(l.archive)
	stage, err := os.MkdirTemp(dir, ".nebula-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	snapshot := filepath.Join(stage, "history.db")
	file := filepath.Join(stage, "backup")
	err = WithStoreLock(l.store, false, func() error {
		db, err := Open(ctx, l.db)
		if err != nil {
			return err
		}
		// VACUUM INTO includes committed WAL frames without copying a live
		// database file or holding a read transaction for the artifact pass.
		_, err = db.ExecContext(ctx, `VACUUM INTO ?`, snapshot)
		if err := errors.Join(err, db.Close()); err != nil {
			return err
		}
		if err := checkHistory(ctx, snapshot, l.store, true); err != nil {
			return err
		}
		return createFile(file, func(f *os.File) error {
			return pack(ctx, f, snapshot, l.store)
		})
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publishFile(file, l.archive)
}

func pack(ctx context.Context, dst io.Writer, snapshot, store string) error {
	db, size, err := openRegular(snapshot)
	if err != nil {
		return err
	}
	defer db.Close()
	header := backupHeader{DBSize: size}
	copy(header.Magic[:], backupMagic)
	if store != "" {
		header.Artifacts = 1
	}
	hash := sha256.New()
	w := io.MultiWriter(hash, dst)
	if err := binary.Write(w, binary.BigEndian, header); err != nil {
		return err
	}
	if err := copyBytes(ctx, w, db, size, make([]byte, 128<<10)); err != nil {
		return err
	}
	if err := scanObjects(ctx, store, w); err != nil {
		return err
	}
	_, err = dst.Write(hash.Sum(nil))
	return err
}

// Restore requires fresh targets, including the store if one was backed up.
// Stage on each target filesystem, then publish the store first. The database
// is the commit point; a crash between publications can leave an unused store.
func Restore(ctx context.Context, source, path, artifacts string) error {
	l := locations{path, artifacts, source}
	if source == "" {
		return errors.New("missing backup source")
	}
	if err := l.resolve(); err != nil {
		return err
	}
	if err := l.newTargets(); err != nil {
		return err
	}
	dir := filepath.Dir(l.db)
	stage, err := os.MkdirTemp(dir, ".nebula-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	snapshot := filepath.Join(stage, "history.db")
	var store string
	if l.store != "" {
		store, err = os.MkdirTemp(filepath.Dir(l.store), ".nebula-restore-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(store)
		if err := os.Mkdir(filepath.Join(store, "sha256"), 0700); err != nil {
			return err
		}
	}
	if err := unpack(ctx, l.archive, snapshot, store); err != nil {
		return err
	}
	// Only let SQLite see the database after verifying the whole stream.
	if err := checkHistory(ctx, snapshot, store, true); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := l.newTargets(); err != nil {
		return err
	}
	if store != "" {
		if err := syncStoreDir(filepath.Join(store, "sha256")); err != nil {
			return err
		}
		if err := syncStoreDir(store); err != nil {
			return err
		}
		if err := os.Rename(store, l.store); err != nil {
			return err
		}
		if err := syncStoreDir(filepath.Dir(l.store)); err != nil {
			return err
		}
	}
	return publishFile(snapshot, l.db)
}

// Link publishes the complete file without replacing a racing creator.
// The private staging name is removed by the caller's deferred cleanup.
func publishFile(staged, destination string) error {
	if err := os.Link(staged, destination); err != nil {
		return err
	}
	return syncStoreDir(filepath.Dir(destination))
}

func unpack(ctx context.Context, source, snapshot, store string) error {
	f, size, err := openRegular(source)
	if err != nil {
		return err
	}
	defer f.Close()
	payload := &io.LimitedReader{R: f, N: size - sha256.Size}
	hash := sha256.New()
	r := io.TeeReader(payload, hash)
	var header backupHeader
	if binary.Read(r, binary.BigEndian, &header) != nil || string(header.Magic[:]) != backupMagic ||
		header.Artifacts > 1 || header.DBSize <= 0 || header.DBSize > payload.N {
		return errors.New("invalid or truncated Nebula backup")
	}
	if (header.Artifacts == 1) != (store != "") {
		return errors.New("artifact destination must match presence of artifacts in backup")
	}
	buf := make([]byte, 128<<10)
	if err := createFile(snapshot, func(db *os.File) error {
		return copyBytes(ctx, db, r, header.DBSize, buf)
	}); err != nil {
		return err
	}
	for payload.N > 0 {
		var obj objectHeader
		if store == "" || binary.Read(r, binary.BigEndian, &obj) != nil || obj.Size < 0 || obj.Size > payload.N {
			return errors.New("invalid backup object header")
		}
		path := filepath.Join(store, "sha256", hex.EncodeToString(obj.Digest[:])+".tar")
		if err := createFile(path, func(dst *os.File) error {
			return obj.copy(ctx, dst, r, buf)
		}); err != nil {
			return err
		}
	}
	var sum [sha256.Size]byte
	if _, err := io.ReadFull(f, sum[:]); err != nil || !bytes.Equal(sum[:], hash.Sum(nil)) {
		return errors.New("backup checksum mismatch")
	}
	return nil
}

func createFile(path string, write func(*os.File) error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = write(f); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
