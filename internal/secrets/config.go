package secrets

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nebula/internal/binding"
	"nebula/internal/extension"
	"nebula/internal/provider"
)

func parse(data []byte, bundles []*extension.Bundle) (*Store, error) {
	root, err := decode(data)
	if err != nil {
		return nil, err
	}
	grants, secrets, resources := root.sub("providers"), root.sub("secrets"), root.sub("resources")
	if !root.only("providers", "secrets", "resources") || grants == nil || secrets == nil || resources == nil {
		return nil, errors.New("expected only providers, secrets and resources objects")
	}
	if len(grants) > binding.MaxCapabilities || len(secrets)+len(resources) > binding.MaxCapabilities {
		return nil, errors.New("too many providers or bindings")
	}
	extensions := make(map[string]*extension.Bundle)
	for _, b := range bundles {
		if b == nil {
			return nil, errors.New("invalid extension")
		}
		name := b.Descriptor().Name
		if extensions[name] != nil {
			return nil, errors.New("invalid or duplicate extension")
		}
		extensions[name] = b
	}

	s := &Store{providers: make(map[string]grant), secrets: make(map[string]source), resources: make(map[string]resource)}
	for name := range grants {
		g, err := parseGrant(name, grants.sub(name), extensions)
		if err != nil {
			return nil, err
		}
		s.providers[name] = g
	}
	// Hash each provider and secret once. Fan-out only copies the resulting
	// pins, even if a large provider config backs every resource.
	pins := make(map[string]string)
	for name := range secrets {
		src, ok := parseSource(secrets.sub(name), s.providers)
		if !binding.ValidName(name) || !ok {
			return nil, errors.New("invalid secret name, source or selector")
		}
		s.secrets[name] = src
		pins[name] = pin("secret", name, src, s.providers[src.Provider].pin)
		s.caps = append(s.caps, binding.Capability{Name: name, Digest: pins[name]})
	}
	for name := range resources {
		spec := resources.sub(name)
		config, refs := spec.sub("config"), spec.sub("secrets")
		kind := spec.text("type")
		if !binding.ValidName(name) || pins[name] != "" || !binding.ValidType(kind) ||
			!spec.only("type", "config", "secrets") || config == nil || refs == nil || len(refs) > binding.MaxRequests {
			return nil, errors.New("invalid or duplicate resource binding")
		}
		res := resource{Type: kind, Config: encode(config), Secrets: make(map[string]string)}
		nested := make(map[string]string)
		for alias := range refs {
			secret := refs.text(alias)
			if !binding.ValidName(alias) || pins[secret] == "" {
				return nil, errors.New("invalid resource alias or unknown secret")
			}
			res.Secrets[alias], nested[alias] = secret, pins[secret]
		}
		s.resources[name] = res
		s.caps = append(s.caps, binding.Capability{Name: name, Type: kind, Digest: pin("resource", name, res, nested)})
	}
	slices.SortFunc(s.caps, func(a, b binding.Capability) int { return cmp.Compare(a.Name, b.Name) })
	return s, nil
}

func parseGrant(name string, spec object, extensions map[string]*extension.Bundle) (grant, error) {
	b := extensions[spec.text("extension")]
	config := spec.sub("config")
	if !binding.ValidName(name) || !spec.only("extension", "provider", "config", "env", "timeout") || config == nil || b == nil {
		return grant{}, errors.New("invalid provider grant or unknown extension")
	}
	command := spec.text("provider")
	if _, explicit := spec["provider"]; !explicit {
		names := b.Providers()
		if len(names) != 1 {
			return grant{}, errors.New("expected an extension with exactly one provider or an explicit provider name")
		}
		command = names[0]
	}
	if len(b.Provider(command)) == 0 {
		return grant{}, errors.New("unknown extension provider")
	}
	timeout := 5 * time.Second
	if _, ok := spec["timeout"]; ok {
		d, err := time.ParseDuration(spec.text("timeout"))
		if err != nil || d <= 0 || d > time.Minute {
			return grant{}, errors.New("expected a positive provider timeout of at most 1m")
		}
		timeout = d
	}
	var env []string
	if raw, present := spec["env"]; present {
		names, ok := raw.([]any)
		if !ok || len(names) > 64 {
			return grant{}, errors.New("expected a list of at most 64 provider environment names")
		}
		for _, raw := range names {
			key, _ := raw.(string)
			switch strings.ToUpper(key) {
			case "HOME", "PATH", "TMPDIR":
				return grant{}, errors.New("reserved provider environment name")
			}
			if !binding.ValidEnv(key) || slices.Contains(env, key) {
				return grant{}, errors.New("invalid or duplicate provider environment name")
			}
			env = append(env, key)
		}
		slices.Sort(env)
	}
	d := b.Descriptor()
	info := Info{Name: name, Extension: d.Name, Provider: command, Version: d.Version, Digest: d.Digest}
	client := provider.Client{Bundle: b, Name: command, Config: encode(config), Env: env, Timeout: timeout}
	return grant{info: info, call: client.Call, pin: pin("provider", info, client.Config, env, timeout)}, nil
}

func parseSource(spec object, grants map[string]grant) (source, bool) {
	if len(spec) == 1 {
		if env := spec.text("env"); binding.ValidEnv(env) {
			return source{Env: env}, true
		}
		if file := spec.text("file"); filepath.IsAbs(file) && !strings.ContainsRune(file, 0) {
			return source{File: file}, true
		}
	}
	src := source{Provider: spec.text("provider"), Mode: spec.text("mode")}
	src.Ref, src.Field = spec.text("ref"), spec.text("field")
	if _, present := spec["mode"]; !present {
		src.Mode = "resolve"
	}
	_, hasField := spec["field"]
	_, granted := grants[src.Provider]
	return src, spec.only("provider", "ref", "field", "mode") && granted &&
		(src.Mode == "resolve" || src.Mode == "acquire") && src.Ref != "" && (!hasField || src.Field != "") &&
		!strings.ContainsRune(src.Ref, 0) && !strings.ContainsRune(src.Field, 0)
}

// All inputs are JSON values from decode or fixed, JSON-safe plan fields.
// Marshal sorts object keys, so formatting and map order don't change pins.
func encode(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func pin(parts ...any) string {
	h := sha256.New()
	h.Write([]byte("nebula-binding-v1\x00"))
	h.Write(encode(parts))
	return hex.EncodeToString(h.Sum(nil))
}
