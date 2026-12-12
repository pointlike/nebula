// Package release describes a build's wire and durable format contracts.
package release

import (
	"errors"
	"fmt"
	"regexp"
)

// Keep in sync with package.json. Experimental builds can set
// -ldflags '-X nebula/internal/release.version=0.1.0-canary'.
var version = "0.1.0"

// StorageEpoch is also enforced by the PostgreSQL leadership fence.
const StorageEpoch = 1

// Manifest is also the upgrade target descriptor. Version is a build label,
// not a compatibility test. Each durable format has its own epoch.
type Manifest struct {
	Version     string `json:"version"`
	MinProtocol int    `json:"minProtocol"`
	MaxProtocol int    `json:"maxProtocol"`
	Storage     int    `json:"storage"`
	History     int    `json:"history"`
}

func Current() Manifest {
	return Manifest{
		Version: version, MinProtocol: 5, MaxProtocol: 6,
		Storage: StorageEpoch, History: 1,
	}
}

var buildLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,99}$`)

func (m Manifest) Validate() error {
	switch {
	case len(m.Version) > 100 || !buildLabel.MatchString(m.Version):
		return errors.New("invalid build version")
	case m.MinProtocol <= 0 || m.MaxProtocol < m.MinProtocol:
		return errors.New("invalid agent protocol range")
	case m.Storage <= 0:
		return errors.New("invalid storage format epoch")
	case m.History <= 0:
		return errors.New("invalid history format epoch")
	}
	return nil
}

// Negotiate selects the highest common agent protocol. Agents do not open
// coordinator databases or replay history; upgrades check those separately.
func Negotiate(a, b Manifest) (int, error) {
	if err := a.Validate(); err != nil {
		return 0, err
	}
	if err := b.Validate(); err != nil {
		return 0, err
	}
	v := min(a.MaxProtocol, b.MaxProtocol)
	if v < max(a.MinProtocol, b.MinProtocol) {
		return 0, fmt.Errorf("no common agent protocol (%d–%d and %d–%d)", a.MinProtocol, a.MaxProtocol, b.MinProtocol, b.MaxProtocol)
	}
	return v, nil
}
