// Package watch polls the files used by a local pipeline without walking its tree.
package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	interval = 100 * time.Millisecond
	debounce = 25 * time.Millisecond
)

// Watcher is for serial use. It holds no open files between polls.
type Watcher struct {
	root, entry string
	files       map[string]fs.FileInfo // slash-separated module names or absolute extras
	pending     bool
}

// New starts with just the entry, relative to the same root as the compiler.
func New(entry, root string) (*Watcher, error) {
	abs, err := filepath.Abs(entry)
	if err != nil {
		return nil, err
	}
	if root == "" {
		root = filepath.Dir(abs)
	} else if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || !validName(filepath.ToSlash(rel)) {
		return nil, fmt.Errorf("pipeline %q is outside --module-root %q", entry, root)
	}
	w := &Watcher{root: root, entry: filepath.ToSlash(rel)}
	if err := w.Track(nil); err != nil {
		return nil, err
	}
	return w, nil
}

func validName(name string) bool {
	_, err := filepath.Localize(name)
	return err == nil && name != "." && !strings.ContainsAny(name, "\\:*?#\x00")
}

// Track replaces the compiled closure and cwd-relative or absolute extra files.
// On compilation failure pass nil to keep watching the last known dependencies.
func (w *Watcher) Track(sources map[string]string, extra ...string) error {
	files := map[string]fs.FileInfo{w.entry: nil}
	if len(sources) == 0 {
		for name := range w.files {
			if !filepath.IsAbs(name) {
				files[name] = nil
			}
		}
	}
	for name := range sources {
		if !validName(name) {
			return fmt.Errorf("invalid module path %q", name)
		}
		if spec, ok := strings.CutPrefix(name, "node_modules/"); ok {
			// .exports entries are virtual mappings. The actual target is
			// also in the closure, under its installed package name.
			if strings.HasPrefix(spec, ".exports/") {
				continue
			}
			pkg, rest, _ := strings.Cut(spec, "/")
			if strings.HasPrefix(pkg, "@") {
				var base string
				base, rest, _ = strings.Cut(rest, "/")
				pkg += "/" + base
			}
			if rest == "" {
				return fmt.Errorf("invalid package module %q", name)
			}
			files["node_modules/"+pkg+"/package.json"] = nil
		}
		files[name] = nil
	}
	for _, path := range extra {
		if path == "" {
			continue
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		files[abs] = nil
	}
	changed, err := w.scan(context.Background(), files, sources)
	if err != nil {
		return err
	}
	w.files, w.pending = files, changed
	return nil
}

// Wait reports one change after a quiet interval. Preserve a pending change
// if the caller cancels during debounce.
func (w *Watcher) Wait(ctx context.Context) error {
	for {
		delay := interval
		if w.pending {
			delay = debounce
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		changed, err := w.scan(ctx, w.files, nil)
		if err != nil {
			w.pending = w.pending || changed
			return err
		}
		if !changed && w.pending {
			w.pending = false
			return nil
		}
		w.pending = changed
	}
}

// Compare sources to what the compiler read, other files to the last poll.
// Thus even an edit during a failed build or fixture load isn't swallowed by
// Track. Idle polls update w.files in place and only read metadata.
func (w *Watcher) scan(ctx context.Context, files map[string]fs.FileInfo, sources map[string]string) (bool, error) {
	root, err := openRoot(w.root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if root != nil {
		defer root.Close()
	}
	dirs := make(map[string]bool)
	changed := false
	for name := range files {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		now, err := stat(root, dirs, name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changed, err
		}
		if now != nil && !now.Mode().IsRegular() {
			return changed, fmt.Errorf("expected a regular file, got %q", name)
		}
		if text, ok := sources[name]; ok && !changed {
			if now == nil || now.Size() != int64(len(text)) {
				changed = true
			} else {
				data, err := root.ReadFile(filepath.FromSlash(name))
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return changed, err
				}
				changed = err != nil || string(data) != text
			}
		} else if then, ok := w.files[name]; ok {
			changed = changed || !same(then, now)
		}
		files[name] = now
	}
	return changed, nil
}

func openRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected a module directory, got %q", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	// OpenRoot follows a final symlink. Reject a swap after Lstat.
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		root.Close()
		return nil, fmt.Errorf("module root %q changed while opening", path)
	}
	return root, nil
}

// Confinement alone would still allow symlinks to other modules inside
// the root. Check each parent once per scan, ignoring directory timestamps.
func stat(root *os.Root, dirs map[string]bool, name string) (fs.FileInfo, error) {
	if filepath.IsAbs(name) {
		return os.Stat(name)
	}
	if root == nil {
		return nil, nil
	}
	for i := range name {
		if name[i] != '/' || dirs[name[:i]] {
			continue
		}
		dir, err := root.Lstat(filepath.FromSlash(name[:i]))
		if err != nil {
			return nil, err
		}
		if !dir.IsDir() {
			return nil, fmt.Errorf("expected a directory, got %q", name[:i])
		}
		dirs[name[:i]] = true
	}
	return root.Lstat(filepath.FromSlash(name))
}

func same(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
