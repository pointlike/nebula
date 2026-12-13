package extension

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	manifestName     = "extension.json"
	maxManifestBytes = 64 << 10
	maxProviders     = 128
	maxArguments     = 128
	maxArgumentBytes = 16 << 10
)

var program = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,254}$`)

type manifest struct {
	Name, Version string
	Protocol      int
	Handlers      map[string][]string
	Providers     map[string][]string
}

func parseManifest(data []byte) (manifest, error) {
	var m manifest
	if !utf8.Valid(data) || !json.Valid(data) {
		return m, errors.New("expected one UTF-8 JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	err := object(d, func(key string) error {
		switch key {
		case "name":
			return d.Decode(&m.Name)
		case "version":
			return d.Decode(&m.Version)
		case "protocol":
			return d.Decode(&m.Protocol)
		case "handlers":
			m.Handlers = make(map[string][]string)
			return object(d, func(name string) error {
				if len(m.Handlers) >= maxHandlers {
					return fmt.Errorf("at most %d handlers are allowed", maxHandlers)
				}
				if !validHandler(name) {
					return fmt.Errorf("invalid or reserved handler %.128q: expected a namespaced name such as acme.deploy", name)
				}
				cmd, err := readCommand(d, false)
				if err != nil {
					return fmt.Errorf("handler %q: %w", name, err)
				}
				m.Handlers[name] = cmd
				return nil
			})
		case "providers":
			m.Providers = make(map[string][]string)
			return object(d, func(name string) error {
				if len(m.Providers) >= maxProviders {
					return fmt.Errorf("at most %d providers are allowed", maxProviders)
				}
				if len(name) > 64 || !publicName.MatchString(name) {
					return errors.New("invalid provider name")
				}
				cmd, err := readCommand(d, true)
				if err != nil {
					return fmt.Errorf("provider %q: %w", name, err)
				}
				m.Providers[name] = cmd
				return nil
			})
		default:
			return fmt.Errorf("unknown field %.64q", key)
		}
	})
	return m, err
}

// The input is syntax-checked above. Match decoded keys exactly: decoding
// directly into a struct would merge duplicates and accept case aliases.
func object(d *json.Decoder, field func(string) error) error {
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected an object")
	}
	seen := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		name := key.(string)
		if seen[name] {
			return fmt.Errorf("duplicate field %.64q", name)
		}
		seen[name] = true
		if err := field(name); err != nil {
			return err
		}
	}
	_, err := d.Token()
	return err
}

func readCommand(d *json.Decoder, provider bool) ([]string, error) {
	var argv []string
	var kind string
	var protocol int
	err := object(d, func(key string) error {
		if provider {
			switch key {
			case "kind":
				return d.Decode(&kind)
			case "protocol":
				return d.Decode(&protocol)
			}
		}
		if key != "command" {
			return fmt.Errorf("unknown field %.64q", key)
		}
		if token, err := d.Token(); err != nil || token != json.Delim('[') {
			return errors.New("expected command to be an array of strings")
		}
		for d.More() {
			token, err := d.Token()
			arg, ok := token.(string)
			// encoding/json substitutes U+FFFD for unpaired surrogates.
			if err != nil || !ok || len(argv) >= maxArguments || len(arg) > maxArgumentBytes || strings.ContainsAny(arg, "\x00\ufffd") {
				return errors.New("invalid or oversized command argument")
			}
			argv = append(argv, arg)
		}
		_, err := d.Token()
		return err
	})
	if err != nil {
		return nil, err
	}
	if provider && (kind != "secrets" || protocol != 1) {
		return nil, errors.New("expected kind secrets and protocol 1")
	}
	if len(argv) == 0 {
		return nil, errors.New("expected a nonempty command")
	}
	if path, local := strings.CutPrefix(argv[0], "./"); !program.MatchString(argv[0]) && !(local && validPath(path)) {
		return nil, errors.New("expected a PATH program or ./executable in the bundle")
	}
	return argv, nil
}
