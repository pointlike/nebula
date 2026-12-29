// Package artifact stores immutable directory snapshots. The archive is also
// the hash input: names, file contents and executable bits determine identity.
package artifact

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type Ref struct {
	Kind   string `json:"kind"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type Store struct {
	dir       string
	s3        *s3Store
	transfers transferStats
}

var errCorrupt = errors.New("corrupt artifact")

func Open(dir string) (*Store, error) {
	dir = filepath.Join(dir, "sha256")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Validate checks a selection of paths relative to a workspace. A snapshot
// of "." captures the entire tree.
func Validate(paths []string) error {
	selected := make(map[string]bool, len(paths))
	for _, name := range paths {
		if !fs.ValidPath(name) || !filepath.IsLocal(name) || strings.Contains(name, `\`) {
			return fmt.Errorf("invalid artifact path %q", name)
		}
		if selected[name] {
			return fmt.Errorf("duplicate artifact path %q", name)
		}
		selected[name] = true
	}
	for _, name := range paths {
		for p := name; p != "."; {
			p = path.Dir(p)
			if selected[p] {
				return fmt.Errorf("overlapping artifact path %q", name)
			}
		}
	}
	return nil
}

// Snapshot publishes only complete objects. A fresh snapshot can repair a
// damaged object if it independently reproduced the exact expected digest.
func (s *Store) Snapshot(ctx context.Context, dir string, paths []string) (Ref, error) {
	if err := Validate(paths); err != nil {
		return Ref{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Ref{}, err
	}
	defer root.Close()
	return s.snapshot(ctx, root, paths)
}

// ValidSnapshotPath checks the directory argument without opening the grant.
// Keep Windows separators and volume names out of paths even on Unix.
func ValidSnapshotPath(name string) bool {
	_, err := filepath.Localize(name)
	return err == nil && !strings.ContainsAny(name, `\:`)
}

var ErrInvalidSnapshotPath = errors.New("invalid snapshot path")

// SnapshotDir captures the contents of name relative to the trusted rootDir.
// The slash-separated name must be a clean directory path without symlinks.
// Use "." to capture the entire root.
func (s *Store) SnapshotDir(ctx context.Context, rootDir, name string) (Ref, error) {
	if !ValidSnapshotPath(name) {
		return Ref{}, fmt.Errorf("%w %q: expected a relative directory or \".\"", ErrInvalidSnapshotPath, name)
	}
	if rootDir == "" {
		return Ref{}, errors.New("missing snapshot read root")
	}
	root, err := openSnapshotDir(nil, filepath.Clean(rootDir))
	if err != nil {
		return Ref{}, err
	}
	if err := s.checkSnapshotRoot(rootDir); err != nil {
		root.Close()
		return Ref{}, err
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "." {
			break
		}
		child, err := openSnapshotDir(root, part)
		root.Close()
		if err != nil {
			return Ref{}, fmt.Errorf("snapshot %q: %w", name, err)
		}
		root = child
	}
	defer root.Close()
	return s.snapshot(ctx, root, []string{"."})
}

// Check the physical store location on capture, when both directories exist.
// A symlink in the store path can put it inside the grant even if this
// particular selection would never visit it.
func (s *Store) checkSnapshotRoot(rootDir string) error {
	resolve := func(dir string) (string, error) {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(abs)
	}
	root, err := resolve(rootDir)
	if err != nil {
		return err
	}
	store, err := resolve(s.dir)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(root, store); err == nil && filepath.IsLocal(rel) {
		return errors.New("place the artifact store outside the snapshot read root")
	}
	return nil
}

// Pin the grant itself, then descend one component at a time. OpenRoot can
// follow links, so check that it opened the directory we inspected.
func openSnapshotDir(parent *os.Root, name string) (*os.Root, error) {
	lstat, open := os.Lstat, os.OpenRoot
	if parent != nil {
		lstat, open = parent.Lstat, parent.OpenRoot
	}
	info, err := lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected a directory, got a file or symlink at %q", name)
	}
	child, err := open(name)
	if err != nil {
		return nil, err
	}
	actual, err := child.Stat(".")
	if err == nil && !os.SameFile(info, actual) {
		err = fmt.Errorf("directory %q changed while opening", name)
	}
	if err != nil {
		child.Close()
		return nil, err
	}
	return child, nil
}

func (s *Store) snapshot(ctx context.Context, root *os.Root, paths []string) (Ref, error) {
	tmp, err := os.CreateTemp(s.dir, ".snapshot-")
	if err != nil {
		return Ref{}, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	hash := sha256.New()
	buf := bufio.NewWriterSize(io.MultiWriter(tmp, hash), 128<<10)
	if err := s.writeTree(ctx, buf, root, paths); err != nil {
		return Ref{}, err
	}
	if err := buf.Flush(); err != nil {
		return Ref{}, err
	}
	info, err := tmp.Stat()
	if err != nil {
		return Ref{}, err
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	ref := Ref{Kind: "tree", Digest: "sha256:" + sum, Size: info.Size()}
	return s.publish(ctx, tmp, ref)
}

// Receive validates the complete object before publishing its name. The
// HTTP data plane never writes partial downloads into the live store.
func (s *Store) Receive(ctx context.Context, ref Ref, src io.Reader) error {
	return s.receive(ctx, ref, src, s.s3 != nil)
}

func (s *Store) receive(ctx context.Context, ref Ref, src io.Reader, publish bool) error {
	if ref.Kind != "tree" || ref.Size < 0 || ref.Size >= 1<<62 ||
		s.s3 != nil && (ref.Size > maxObject || !canonicalDigest.MatchString(ref.Digest)) {
		return errors.New("invalid tree reference")
	}
	tmp, err := os.CreateTemp(s.dir, ".receive-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := copyVerified(ctx, tmp, src, ref); err != nil {
		return err
	}
	if publish {
		_, err = s.publish(ctx, tmp, ref)
	} else {
		_, err = s.publishLocal(ctx, tmp, ref)
	}
	return err
}

func copyVerified(ctx context.Context, dst io.Writer, src io.Reader, ref Ref) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(reader{ctx, src}, ref.Size+1))
	if err != nil {
		return err
	}
	if n != ref.Size || "sha256:"+hex.EncodeToString(h.Sum(nil)) != ref.Digest {
		return fmt.Errorf("%w: transfer digest or size mismatch", errCorrupt)
	}
	return nil
}

func (s *Store) publish(ctx context.Context, tmp *os.File, ref Ref) (Ref, error) {
	if s.s3 != nil {
		if err := s.publishRemote(ctx, tmp, ref); err != nil {
			return Ref{}, err
		}
	}
	return s.publishLocal(ctx, tmp, ref)
}

func (s *Store) publishLocal(ctx context.Context, tmp *os.File, ref Ref) (Ref, error) {
	sum := strings.TrimPrefix(ref.Digest, "sha256:")
	if err := ctx.Err(); err != nil {
		return Ref{}, err
	}
	// Avoid syncing a redundant temporary archive on unchanged checkouts.
	err := s.readLocal(ctx, ref.Digest, ref.Size, nil)
	if err == nil {
		return ref, nil
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return Ref{}, err
	}
	if err := tmp.Sync(); err != nil {
		return Ref{}, err
	}
	// Racing producers can only publish bytes with the same digest.
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, sum+".tar")); err != nil {
		return Ref{}, err
	}
	// Flush the directory entry before SQLite can commit a reference to it.
	if runtime.GOOS != "windows" {
		parent, err := os.Open(s.dir)
		if err != nil {
			return Ref{}, err
		}
		defer parent.Close()
		if err := parent.Sync(); err != nil {
			return Ref{}, err
		}
	}
	return ref, nil
}

func (s *Store) writeTree(ctx context.Context, dst io.Writer, root *os.Root, paths []string) error {
	store, err := os.Stat(s.dir)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(dst)
	scratch := make([]byte, 64<<10)
	visit := func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() && os.SameFile(info, store) {
			return errors.New("place the artifact store outside the source tree")
		}
		if name == "." {
			return nil
		}
		header := &tar.Header{Name: name, Mode: 0644, Typeflag: tar.TypeReg}
		switch {
		case info.IsDir():
			header.Mode, header.Typeflag = 0755, tar.TypeDir
			return archive.WriteHeader(header)
		case info.Mode().IsRegular():
			header.Size = info.Size()
			if info.Mode()&0111 != 0 {
				header.Mode = 0755
			}
		default:
			return fmt.Errorf("unsupported artifact entry %q (%s)", name, info.Mode().Type())
		}
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		f, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.CopyBuffer(archive, reader{ctx, f}, scratch)
		return err
	}
	for _, name := range slices.Sorted(slices.Values(paths)) {
		if err := fs.WalkDir(root.FS(), name, visit); err != nil {
			return fmt.Errorf("snapshot %q: %w", name, err)
		}
	}
	return archive.Close()
}

// Check cancellation between chunks even when copying a single large file.
type reader struct {
	ctx context.Context
	r   io.Reader
}

func (r reader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func (s *Store) Verify(ctx context.Context, ref Ref) error {
	if ref.Kind != "tree" || ref.Size < 0 {
		return errors.New("invalid tree artifact reference")
	}
	if s.s3 != nil {
		return s.verifyRemote(ctx, ref)
	}
	return s.readLocal(ctx, ref.Digest, ref.Size, nil)
}

func (s *Store) Archive(digest string) (*os.File, error) {
	return s.ArchiveContext(context.Background(), digest)
}

func (s *Store) ArchiveContext(ctx context.Context, digest string) (*os.File, error) {
	if s.s3 != nil {
		if err := s.fetch(ctx, digest); err != nil {
			return nil, err
		}
	}
	return s.archiveLocal(digest)
}

func (s *Store) archiveLocal(digest string) (*os.File, error) {
	sum, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(sum) != sha256.Size*2 {
		return nil, fmt.Errorf("invalid artifact digest %q", digest)
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return nil, fmt.Errorf("invalid artifact digest %q", digest)
	}
	return os.Open(filepath.Join(s.dir, sum+".tar"))
}

func (s *Store) readLocal(ctx context.Context, digest string, size int64, dest *os.Root) error {
	f, err := s.archiveLocal(digest)
	if err != nil {
		return fmt.Errorf("open artifact %s: %w", digest, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular artifact file: %s", digest)
	}
	if size >= 0 && info.Size() != size {
		return fmt.Errorf("%w: invalid size for %s", errCorrupt, digest)
	}
	hash := sha256.New()
	buf := bufio.NewReaderSize(io.TeeReader(reader{ctx, f}, hash), 128<<10)
	if dest != nil {
		if err := extract(buf, dest); err != nil {
			return fmt.Errorf("extract artifact %s: %w", digest, err)
		}
	}
	// Include any bytes after the tar end marker in the verification.
	if _, err := io.Copy(io.Discard, buf); err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("%w: digest mismatch for %s", errCorrupt, digest)
	}
	return nil
}

// Materialize always creates a fresh directory. It never shares writable
// inodes with a snapshot or another consumer of the same snapshot.
func (s *Store) Materialize(ctx context.Context, digest, dir string) (err error) {
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if s.s3 != nil {
		if err := s.fetch(ctx, digest); err != nil {
			return err
		}
	}
	return s.readLocal(ctx, digest, -1, root)
}

func extract(src io.Reader, root *os.Root) error {
	archive := tar.NewReader(src)
	buf := make([]byte, 64<<10)
	// Hide File.ReadFrom so CopyBuffer reuses one buffer for the whole tree.
	var dst struct{ io.Writer }
	for {
		h, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name, err := filepath.Localize(h.Name)
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			if err := root.MkdirAll(name, 0755); err != nil {
				return err
			}
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("unsupported entry %q", name)
		}
		const flags = os.O_CREATE | os.O_EXCL | os.O_WRONLY
		mode := 0644 | h.FileInfo().Mode()&0111
		f, err := root.OpenFile(name, flags, mode)
		if errors.Is(err, os.ErrNotExist) {
			// A selection of individual files can omit parent directory headers.
			if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				return err
			}
			f, err = root.OpenFile(name, flags, mode)
		}
		if err != nil {
			return err
		}
		dst.Writer = f
		_, copyErr := io.CopyBuffer(&dst, archive, buf)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return err
		}
	}
}
