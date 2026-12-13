package extension

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
)

// Bundle holds the private snapshot of an explicitly trusted extension.
// Loading pins the code, not its interpreter or host environment. It does
// not grant isolation: running an extension runs code as the worker.
type Bundle struct {
	descriptor Descriptor
	handlers   map[string][]string
	files      map[string]file
	paths      []string
}

// Descriptor returns a detached copy suitable for a fleet advertisement.
func (b *Bundle) Descriptor() Descriptor {
	return b.descriptor.Clone()
}

// Command returns literal argv, or nil if the handler is not in this bundle.
func (b *Bundle) Command(handler string) []string {
	return slices.Clone(b.handlers[handler])
}

// Fixtures returns the captured tests.json, or nil if it was absent. Its
// contents are interpreted only by the CLI's conformance checks.
func (b *Bundle) Fixtures() ([]byte, error) {
	f, ok := b.files["tests.json"]
	if !ok {
		return nil, nil
	}
	if f.mode.IsDir() || len(f.data) > 1<<20 {
		return nil, errors.New("tests.json must be a regular file of at most 1 MiB")
	}
	return bytes.Clone(f.data), nil
}

// Check checks command availability for CLI diagnostics without running
// anything. A coordinator loading an agent's bundle need not have its tools.
func (b *Bundle) Check() error {
	for _, name := range b.descriptor.Handlers {
		program := b.handlers[name][0]
		if path, local := strings.CutPrefix(program, "./"); local {
			if b.files[path].mode&0100 == 0 {
				return fmt.Errorf("handler %q: missing or non-executable bundle program %q", name, program)
			}
		} else if _, err := exec.LookPath(program); err != nil {
			return fmt.Errorf("handler %q: %w", name, err)
		}
	}
	return nil
}

// Load snapshots the entire operator-selected directory once.
func Load(dir string) (*Bundle, error) {
	bundles, err := LoadAll([]string{dir})
	if err != nil {
		return nil, err
	}
	return bundles[0], nil
}

// LoadAll returns bundles in name order. Charge the remaining aggregate
// budgets before reading each file, not after loading a whole bundle.
func LoadAll(dirs []string) ([]*Bundle, error) {
	if len(dirs) > maxBundles {
		return nil, fmt.Errorf("at most %d extension bundles are allowed", maxBundles)
	}
	var bundles []*Bundle
	var descriptors []Descriptor
	remainingBytes, remainingEntries := int64(maxTotalBytes), maxTotalEntries
	for _, dir := range dirs {
		files, err := readSnapshot(dir, min(remainingBytes, maxBundleBytes), min(remainingEntries, maxBundleEntries))
		if err != nil {
			return nil, fmt.Errorf("extension %q: %w", dir, err)
		}
		manifest, ok := files[manifestName]
		if !ok || manifest.mode.IsDir() {
			return nil, fmt.Errorf("extension %q: expected a regular %s", dir, manifestName)
		}
		m, err := parseManifest(manifest.data)
		if err != nil {
			return nil, fmt.Errorf("extension %q: %s: %w", dir, manifestName, err)
		}
		b := &Bundle{handlers: m.Handlers, files: files, paths: slices.Sorted(maps.Keys(files))}
		pin, size := b.pin()
		remainingBytes -= size
		remainingEntries -= len(files)
		b.descriptor = Descriptor{
			Name: m.Name, Version: m.Version, Protocol: m.Protocol,
			Digest: pin, Handlers: slices.Sorted(maps.Keys(m.Handlers)),
		}
		bundles = append(bundles, b)
		descriptors = append(descriptors, b.descriptor)
	}
	if err := ValidateDescriptors(descriptors); err != nil {
		return nil, err
	}
	slices.SortFunc(bundles, func(a, b *Bundle) int { return cmp.Compare(a.descriptor.Name, b.descriptor.Name) })
	return bundles, nil
}

// Length-frame both variable fields. Only slash-separated relative names,
// entry types, execute bits and the captured bytes enter the pin.
func (b *Bundle) pin() (string, int64) {
	h := sha256.New()
	h.Write([]byte("nebula-extension-v1\x00"))
	var size int64
	for _, path := range b.paths {
		f := b.files[path]
		fmt.Fprintf(h, "%d:%s:%o:%d:", len(path), path, f.mode, len(f.data))
		h.Write(f.data)
		size += int64(len(f.data))
	}
	return hex.EncodeToString(h.Sum(nil)), size
}
