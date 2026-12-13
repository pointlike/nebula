package secrets

import (
	"errors"
	"io"
	"os"
)

var errFile = errors.New("invalid or oversized binding file")

// Follow rotation symlinks, but only read bounded, regular files. Check the
// opened handle too, and cap reads even if the file grows after Stat.
func readFile(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errFile
	}
	f, err := os.OpenFile(path, readFlags, 0)
	if err != nil {
		return nil, errFile
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errFile
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errFile
	}
	return data, nil
}
