package extension

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxBundleBytes   = 32 << 20
	maxTotalBytes    = 64 << 20
	maxBundleEntries = 2048
	maxTotalEntries  = 8192
)

type file struct {
	mode fs.FileMode // ModeDir for directories, otherwise only execute bits
	data []byte
}

func validPath(name string) bool {
	return len(name) <= 1024 && name != "." && fs.ValidPath(name) &&
		!strings.ContainsAny(name, `\:`) && strings.Count(name, "/") < 32
}

func openRoot(dir string) (*os.Root, error) {
	if dir == "" {
		return nil, errors.New("expected an extension directory")
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected a directory, not a file or symlink: %q", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// OpenRoot follows a final symlink. Reject a replacement between Lstat
	// and OpenRoot before using the handle for either reads or writes.
	actual, err := root.Stat(".")
	if err == nil && !os.SameFile(info, actual) {
		err = fmt.Errorf("extension directory %q changed while opening", dir)
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

type snapshot struct {
	root       *os.Root
	files      map[string]file
	bytesLeft  int64
	maxEntries int
}

func readSnapshot(dir string, maxBytes int64, maxEntries int) (map[string]file, error) {
	root, err := openRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	s := snapshot{root, make(map[string]file), maxBytes, maxEntries}
	if err := s.captureDir(".", d); err != nil {
		return nil, err
	}
	return s.files, nil
}

// WalkDir would buffer even a directory far beyond the entry cap.
func (s *snapshot) captureDir(name string, d *os.File) error {
	for {
		children, err := d.Readdirnames(128)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := s.capture(path.Join(name, child)); err != nil {
				return err
			}
		}
	}
}

func (s *snapshot) capture(name string) error {
	if len(s.files) >= s.maxEntries {
		return errors.New("extension entry limit exceeded")
	}
	if _, seen := s.files[name]; seen || !validPath(name) {
		return fmt.Errorf("invalid or duplicate extension path %q", name)
	}
	local := filepath.FromSlash(name)
	info, err := s.root.Lstat(local)
	if err != nil {
		return err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported extension entry %q (%s)", name, info.Mode().Type())
	}
	f, err := s.root.OpenFile(local, readFlags, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Type() != actual.Mode().Type() || !os.SameFile(info, actual) {
		return fmt.Errorf("extension entry %q changed during load", name)
	}
	if actual.IsDir() {
		s.files[name] = file{mode: fs.ModeDir}
		return s.captureDir(name, f)
	}
	size := actual.Size()
	if size < 0 || size > s.bytesLeft || name == manifestName && size > maxManifestBytes {
		return fmt.Errorf("extension size limit exceeded at %q", name)
	}
	// One bounded allocation; the extra byte detects growth and files that
	// report zero size but return data. Never retain a silently truncated file.
	data := make([]byte, size+1)
	n, err := io.ReadFull(f, data)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	if int64(n) != size {
		return fmt.Errorf("extension entry %q changed size during load", name)
	}
	s.files[name] = file{mode: actual.Mode() & 0111, data: data[:n]}
	s.bytesLeft -= size
	return nil
}

// Materialize restores a snapshot into a new, empty private directory
// supplied and cleaned up by the caller. Never overwrite an existing entry.
func (b *Bundle) Materialize(dir string) error {
	root, err := openRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	_, err = d.Readdirnames(1)
	d.Close()
	if err == nil {
		return errors.New("extension work directory is not empty")
	}
	if err != io.EOF {
		return err
	}
	// Sorted paths always create a directory before its children.
	for _, name := range b.paths {
		entry := b.files[name]
		local := filepath.FromSlash(name)
		if entry.mode.IsDir() {
			if err := root.Mkdir(local, 0700); err != nil {
				return err
			}
			continue
		}
		f, err := root.OpenFile(local, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|entry.mode)
		if err != nil {
			return err
		}
		_, err = f.Write(entry.data)
		if err == nil && entry.mode != 0 {
			err = f.Chmod(0600 | entry.mode) // restore even under a restrictive umask
		}
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}
