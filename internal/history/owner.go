package history

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"

	"nebula/internal/engine"
)

// Claim distinguishes an absent owner from a live attempt whose result has
// not been committed yet. One coordinator owns all its submissions; standalone
// processes claim only their own ID. Readers and signal writers need no lock.
// The OS releases ownership on process death, even if a sidecar remains.
func (s *SQLite) Claim(id string) (release func(), err error) {
	if s.pg {
		// The coordinator already owns the fenced PostgreSQL lease.
		if id != "" {
			return nil, fmt.Errorf("PostgreSQL history requires a coordinator; cannot claim standalone run %q", id)
		}
		return func() {}, nil
	}
	path, err := filepath.EvalSymlinks(s.path)
	if err != nil {
		return nil, err
	}
	scope, label := "coordinator", "coordinator"
	if id != "" {
		scope = fmt.Sprintf("run-%x", sha256.Sum256([]byte(id)))
		label = fmt.Sprintf("run %q", id)
	}
	release, err = claim(path + ".nebula-" + scope + ".lock")
	if err == engine.ErrConflict {
		return nil, fmt.Errorf("%w: %s already has a live owner", err, label)
	}
	return release, err
}
