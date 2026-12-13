package cluster

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"nebula/internal/extension"
)

type extensionList []extension.Descriptor

var errExtensions = errors.New("invalid extension registration")

// Bound decoding independently of the command frame limit. Even the largest
// canonical registration (64 bundles, 128 handlers) fits in 64 KiB.
func (list *extensionList) UnmarshalJSON(data []byte) error {
	if len(data) > 64<<10 {
		return errExtensions
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var installed []extension.Descriptor
	if d.Decode(&installed) != nil || installed == nil || extension.ValidateDescriptors(installed) != nil {
		return errExtensions
	}
	slices.SortFunc(installed, func(a, b extension.Descriptor) int { return cmp.Compare(a.Name, b.Name) })
	*list = installed
	return nil
}

// Namespaced steps other than the two workspace operations cannot fall
// back to the unpinned built-in protocol, even if metadata is omitted.
func extensionHandler(name string) bool {
	return strings.Contains(name, ".") && name != "workspace.exec" && name != "workspace.snapshot"
}

func descriptorFor(list []extension.Descriptor, name string) *extension.Descriptor {
	for i := range list {
		if _, ok := slices.BinarySearch(list[i].Handlers, name); ok {
			return &list[i]
		}
	}
	return nil
}

// Freeze the exact grants once per session. The scheduler sees logical
// names; offers and adoptions use the same grants, with empty pins only
// for built-ins. An installed bundle never grants any handlers by itself.
func (h *Hub) matchHandlers(advertised, allowed []string, installed []extension.Descriptor, version int) ([]string, map[string]string) {
	grants := make(map[string]string, len(advertised))
	effective := advertised[:0]
	for _, name := range advertised {
		if name == "*" || !slices.Contains(allowed, name) {
			continue
		}
		var digest string
		if extensionHandler(name) {
			want := descriptorFor(h.Extensions, name)
			got := descriptorFor(installed, name)
			if version < 6 || want == nil || got == nil || !want.Equal(*got) {
				continue
			}
			digest = want.Digest
		}
		grants[name] = digest
		effective = append(effective, name)
	}
	clear(advertised[len(effective):])
	return effective, grants
}

func cloneExtensions(list []extension.Descriptor) []extension.Descriptor {
	out := slices.Clone(list)
	for i := range out {
		out[i] = list[i].Clone()
	}
	return out
}

// The coordinator's allowlist can include entirely remote bundles. Only
// installed, enabled bundles describe the embedded executor.
func (h *Hub) localExtensions(handlers []string) []extension.Descriptor {
	var out []extension.Descriptor
	for _, d := range h.Extensions {
		if !slices.ContainsFunc(d.Handlers, func(name string) bool { return !slices.Contains(handlers, name) }) {
			out = append(out, d.Clone())
		}
	}
	return out
}
