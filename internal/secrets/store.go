// Package secrets loads immutable worker binding plans. Only the public
// capabilities and provider summaries are suitable for advertisement.
package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"nebula/internal/binding"
	"nebula/internal/extension"
	"nebula/internal/provider"
)

// Info identifies a provider grant without disclosing its settings.
type Info struct {
	Name      string `json:"name"`
	Extension string `json:"extension"`
	Provider  string `json:"provider"`
	Version   string `json:"version"`
	Digest    string `json:"digest"`
}

// Store contains selectors, never resolved values. A nil Store is empty.
type Store struct {
	providers map[string]grant
	secrets   map[string]source
	resources map[string]resource
	caps      []binding.Capability
}

type providerCall func(context.Context, string, provider.Selector, string) (provider.Result, error)

type grant struct {
	info Info
	call providerCall
	pin  string
}

type source struct {
	Env, File, Provider, Mode string
	provider.Selector
}

type resource struct {
	Type    string            `json:"type"`
	Config  json.RawMessage   `json:"config"`
	Secrets map[string]string `json:"secrets"`
}

// Load snapshots the configuration. Secret files and host environment
// variables need only exist on the worker, at acquisition time.
func Load(path string, bundles []*extension.Bundle) (*Store, error) {
	if path == "" {
		return &Store{}, nil
	}
	data, err := readFile(path, 1<<20)
	if err != nil {
		return nil, errors.New("cannot read bindings: expected a regular file of at most 1 MiB")
	}
	return parse(data, bundles)
}

func (s *Store) Capabilities() []binding.Capability {
	if s == nil {
		return nil
	}
	return slices.Clone(s.caps)
}

func (s *Store) Providers() []Info {
	if s == nil {
		return nil
	}
	var infos []Info
	for _, name := range slices.Sorted(maps.Keys(s.providers)) {
		infos = append(infos, s.providers[name].info)
	}
	return infos
}

// ProviderFor returns the public grant name for a provider-backed secret.
func (s *Store) ProviderFor(name string) string {
	if s == nil {
		return ""
	}
	return s.secrets[name].Provider
}

// Test acquires and releases one logical binding without exposing its contents.
func (s *Store) Test(ctx context.Context, name string) error {
	if s == nil {
		return errors.New("unknown binding")
	}
	c, ok := binding.Find(s.caps, name)
	if !ok {
		return errors.New("unknown binding")
	}
	session, err := s.Acquire(ctx, []binding.Request{{Env: "BINDING", Name: name, Type: c.Type}})
	if err != nil {
		return err
	}
	return session.Close()
}
