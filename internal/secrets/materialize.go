package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Materialize writes only to a new private directory owned and removed by
// the caller. visible is its absolute path as seen by the consuming process.
func (s *Session) Materialize(dir, visible string) (map[string]string, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(visible) || strings.ContainsRune(visible, 0) {
		return nil, errors.New("invalid visible binding directory")
	}
	root, err := privateDir(dir)
	if err != nil {
		return nil, errors.New("expected an empty private binding directory")
	}
	defer root.Close()

	paths := make(map[string]string)
	for i, v := range s.values {
		file := fmt.Sprintf("secret-%d", i)
		if err := writePrivate(root, file, v.data); err != nil {
			return nil, err
		}
		paths[v.name] = filepath.Join(visible, file)
	}
	for i, name := range slices.Sorted(maps.Keys(s.resources)) {
		res := s.resources[name]
		files := make(map[string]string, len(res.Secrets))
		for alias, secret := range res.Secrets {
			files[alias] = paths[secret]
		}
		res.Secrets = files
		data, err := json.Marshal(res)
		if err != nil {
			return nil, errors.New("cannot encode bound resource")
		}
		file := fmt.Sprintf("resource-%d.json", i)
		if err := writePrivate(root, file, data); err != nil {
			return nil, err
		}
		paths[name] = filepath.Join(visible, file)
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	env := make(map[string]string, len(s.requests))
	for _, req := range s.requests {
		env[req.Env] = paths[req.Name]
	}
	return env, nil
}

func privateDir(dir string) (*os.Root, error) {
	info, err := os.Lstat(filepath.Clean(dir))
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("not private")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	d, err := root.Open(".")
	if err == nil {
		defer d.Close()
		if actual, err := d.Stat(); err == nil && os.SameFile(info, actual) {
			if _, err := d.Readdirnames(1); err == io.EOF {
				return root, nil
			}
		}
	}
	root.Close()
	return nil, errors.New("not empty or replaced")
}

func writePrivate(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot create binding file")
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.New("cannot write binding file")
	}
	return nil
}
