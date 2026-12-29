package secrets

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"nebula/internal/binding"
	"nebula/internal/provider"
)

// FixtureBindings builds one local conformance case. Each environment name
// maps to literal file contents or a resource with literal secret aliases.
// Only this in-memory resolver can supply values: no worker configuration,
// host selectors or provider commands are accepted.
func FixtureBindings(data []byte) (*Store, []binding.Request, error) {
	files, err := decode(data)
	if err != nil || len(files) == 0 || len(files) > binding.MaxRequests {
		return nil, nil, errors.New("bindings must be an object with 1 to 16 unique environment names")
	}
	values := make(map[string][]byte)
	resolve := func(_ context.Context, _ string, sel provider.Selector, _ string) (provider.Result, error) {
		return provider.Result{Value: values[sel.Ref]}, nil
	}
	store := &Store{
		providers: map[string]grant{"fixture": {call: resolve}},
		secrets:   make(map[string]source),
		resources: make(map[string]resource),
	}
	addSecret := func(name, text string) error {
		if len(text) == 0 || len(text) > provider.MaxValue {
			return errors.New("expected literal fixture contents of 1 byte to 64 KiB")
		}
		if len(values) >= binding.MaxRequests {
			return errors.New("at most 16 fixture secrets including resource aliases")
		}
		values[name] = []byte(text)
		store.secrets[name] = source{Provider: "fixture", Mode: "resolve", Selector: provider.Selector{Ref: name}}
		return nil
	}
	var requests []binding.Request
	for i, env := range slices.Sorted(maps.Keys(files)) {
		// Generated names keep requests and capabilities in canonical order.
		name := fmt.Sprintf("file-%02d", i)
		req := binding.Request{Env: env, Name: name}
		if text, ok := files[env].(string); ok {
			if err := addSecret(name, text); err != nil {
				return nil, nil, err
			}
		} else {
			spec := files.sub(env)
			config, aliases := spec.sub("config"), spec.sub("secrets")
			req.Type = spec.text("type")
			if !spec.only("type", "config", "secrets") || !binding.ValidType(req.Type) || config == nil || aliases == nil {
				return nil, nil, errors.New("expected literal file contents or a typed fixture resource")
			}
			res := resource{Type: req.Type, Config: encode(config), Secrets: make(map[string]string)}
			for alias := range aliases {
				if !binding.ValidName(alias) {
					return nil, nil, errors.New("invalid fixture resource alias")
				}
				secret := fmt.Sprintf("secret-%d", len(values))
				if err := addSecret(secret, aliases.text(alias)); err != nil {
					return nil, nil, err
				}
				res.Secrets[alias] = secret
			}
			store.resources[name] = res
		}
		requests = append(requests, req)
		store.caps = append(store.caps, binding.Capability{Name: name, Type: req.Type, Digest: pin("fixture", req)})
	}
	if err := binding.Validate(requests); err != nil {
		return nil, nil, err
	}
	return store, requests, nil
}
