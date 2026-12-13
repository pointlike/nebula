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
	providers  map[string][]string
	files      map[string]file
	paths      []string
}

// Descriptor returns a detached handler contract. Only advertise bundles
// with handlers; provider-only bundles still have a local identity and pin.
func (b *Bundle) Descriptor() Descriptor {
	return b.descriptor.Clone()
}

// Command returns literal argv, or nil if the handler is not in this bundle.
func (b *Bundle) Command(handler string) []string {
	return slices.Clone(b.handlers[handler])
}

// Providers lists the private, bundle-local providers in name order.
func (b *Bundle) Providers() []string {
	return slices.Sorted(maps.Keys(b.providers))
}

// Provider returns literal argv, or nil if name isn't a provider.
func (b *Bundle) Provider(name string) []string {
	return slices.Clone(b.providers[name])
}

// Fixtures returns the captured tests.json, or nil if it was absent. Its
// contents are interpreted only by the CLI's conformance checks.
func (b *Bundle) Fixtures() ([]byte, error) {
	return b.fixtures("tests.json")
}

// ProviderFixtures returns the captured provider-tests.json, or nil if absent.
func (b *Bundle) ProviderFixtures() ([]byte, error) {
	return b.fixtures("provider-tests.json")
}

func (b *Bundle) fixtures(name string) ([]byte, error) {
	f, ok := b.files[name]
	if !ok {
		return nil, nil
	}
	if f.mode.IsDir() || len(f.data) > 1<<20 {
		return nil, fmt.Errorf("%s must be a regular file of at most 1 MiB", name)
	}
	return bytes.Clone(f.data), nil
}

// Check checks command availability for CLI diagnostics without running
// anything. A coordinator loading an agent's bundle need not have its tools.
func (b *Bundle) Check() error {
	for _, name := range b.descriptor.Handlers {
		if err := b.checkProgram(b.handlers[name][0]); err != nil {
			return fmt.Errorf("handler %q: %w", name, err)
		}
	}
	for _, name := range b.Providers() {
		if err := b.checkProgram(b.providers[name][0]); err != nil {
			return fmt.Errorf("provider %q: command unavailable", name)
		}
	}
	return nil
}

func (b *Bundle) checkProgram(program string) error {
	if path, local := strings.CutPrefix(program, "./"); local {
		if b.files[path].mode&0100 == 0 {
			return fmt.Errorf("missing or non-executable bundle program %q", program)
		}
		return nil
	}
	_, err := exec.LookPath(program)
	return err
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
		if len(m.Handlers) == 0 && len(m.Providers) == 0 {
			return nil, errors.New("extension must declare at least one handler or provider")
		}
		b := &Bundle{handlers: m.Handlers, providers: m.Providers, files: files, paths: slices.Sorted(maps.Keys(files))}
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
	if err := validateDescriptors(descriptors, true); err != nil {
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
