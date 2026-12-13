// Package extension loads explicitly granted, immutable handler and provider bundles.
package extension

import "slices"

// Descriptor is the public, portable identity of a handler bundle.
// Commands, local paths and source bytes never enter fleet advertisements.
type Descriptor struct {
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Protocol int      `json:"protocol"`
	Digest   string   `json:"digest"`
	Handlers []string `json:"handlers"`
}

const Protocol = 1

// Equal compares the full advertised contract, not just its version label.
func (d Descriptor) Equal(other Descriptor) bool {
	return d.Name == other.Name && d.Version == other.Version && d.Protocol == other.Protocol &&
		d.Digest == other.Digest && slices.Equal(d.Handlers, other.Handlers)
}

func (d Descriptor) Clone() Descriptor {
	d.Handlers = slices.Clone(d.Handlers)
	return d
}
