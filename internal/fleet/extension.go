package fleet

import (
	"cmp"
	"slices"

	"nebula/internal/extension"
)

// Extensions lists both grants without installations and installations without
// grants. A scheduler capability alone is not evidence of an installed bundle.
func Extensions(expected []extension.Descriptor, agents []Agent) []ExtensionInfo {
	index := newExtensionIndex(expected, "")
	for i := range agents {
		index.add(&agents[i])
	}
	out := make([]ExtensionInfo, 0, len(index.handlers))
	for _, info := range index.handlers {
		info.sortProviders()
		out = append(out, *info)
	}
	slices.SortFunc(out, func(a, b ExtensionInfo) int { return cmp.Compare(a.Handler, b.Handler) })
	return out
}

func (info *ExtensionInfo) sortProviders() {
	slices.SortFunc(info.Providers, func(a, b Provider) int { return cmp.Compare(a.Agent, b.Agent) })
}

type extensionIndex struct {
	only     string
	grants   map[string]*extension.Descriptor
	handlers map[string]*ExtensionInfo
}

func newExtensionIndex(expected []extension.Descriptor, only string) extensionIndex {
	idx := extensionIndex{
		only: only, grants: make(map[string]*extension.Descriptor), handlers: make(map[string]*ExtensionInfo),
	}
	for i := range expected {
		if only != "" && !slices.Contains(expected[i].Handlers, only) {
			continue
		}
		d := expected[i].Clone()
		idx.grants[d.Name] = &d
		for _, name := range d.Handlers {
			idx.handlers[name] = &ExtensionInfo{Handler: name, Expected: &d, Providers: []Provider{}}
		}
	}
	return idx
}

// Join each installed bundle once. During inspection track availability of
// the whole bundle, but only materialize the requested handler's providers.
func (idx extensionIndex) add(a *Agent) bool {
	if len(a.Extensions) == 0 {
		return false
	}
	effective := make(map[string]bool, len(a.Handlers))
	for _, name := range a.Handlers {
		effective[name] = true
	}
	available := false
	for _, d := range a.Extensions {
		g := idx.grants[d.Name]
		match := g != nil && g.Equal(d)
		for _, name := range d.Handlers {
			info := idx.handlers[name]
			if info == nil {
				if idx.only != "" && name != idx.only {
					continue
				}
				info = &ExtensionInfo{Handler: name}
				idx.handlers[name] = info
			}
			state := providerState(a, info.Expected != nil, match, effective[name])
			available = available || state == "available"
			if idx.only == "" || name == idx.only {
				info.Providers = append(info.Providers, Provider{
					Agent: a.ID, Name: d.Name, Version: d.Version, Digest: d.Digest, State: state,
				})
			}
		}
	}
	return available
}

func providerState(a *Agent, granted, match, enabled bool) string {
	switch {
	case !granted:
		return "ungranted"
	case !match:
		return "mismatch"
	case !a.Connected:
		return "offline"
	case !enabled:
		return "disabled"
	case accepting(a):
		return "available"
	case a.State != "" && a.State != "available":
		return a.State
	case a.Quarantined:
		return "quarantined"
	case !a.Healthy:
		return "unhealthy"
	case a.Maintenance:
		return "maintenance"
	default:
		return "draining"
	}
}
