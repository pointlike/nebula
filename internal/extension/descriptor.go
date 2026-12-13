package extension

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	maxBundles  = 64
	maxHandlers = 128
)

var (
	publicName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(\.[A-Za-z0-9][A-Za-z0-9_-]*)*$`)
	version    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,63}$`)
	digest     = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func validHandler(name string) bool {
	if len(name) > 128 || !publicName.MatchString(name) {
		return false
	}
	namespace, _, ok := strings.Cut(name, ".")
	return ok && !strings.EqualFold(namespace, "workspace") && !strings.EqualFold(namespace, "nebula")
}

// ValidateDescriptors checks a complete registration, without trusting the
// sender to have used LoadAll. Handler lists must already be canonical.
func ValidateDescriptors(descriptors []Descriptor) error {
	return validateDescriptors(descriptors, false)
}

func validateDescriptors(descriptors []Descriptor, allowProviderOnly bool) error {
	if len(descriptors) > maxBundles {
		return fmt.Errorf("at most %d extension bundles are allowed", maxBundles)
	}
	names, handlers := make(map[string]bool), make(map[string]bool)
	for _, d := range descriptors {
		if len(d.Name) > 64 || !publicName.MatchString(d.Name) {
			return errors.New("invalid extension name")
		}
		if names[d.Name] {
			return fmt.Errorf("duplicate extension name %q", d.Name)
		}
		names[d.Name] = true
		if !version.MatchString(d.Version) {
			return fmt.Errorf("extension %q: invalid version", d.Name)
		}
		if d.Protocol != Protocol {
			return fmt.Errorf("extension %q: expected protocol %d", d.Name, Protocol)
		}
		if !digest.MatchString(d.Digest) {
			return fmt.Errorf("extension %q: invalid SHA-256 digest", d.Name)
		}
		if !allowProviderOnly && len(d.Handlers) == 0 || len(d.Handlers) > maxHandlers-len(handlers) {
			return fmt.Errorf("extension %q: expected at least one handler and at most %d in total", d.Name, maxHandlers)
		}
		for i, name := range d.Handlers {
			if !validHandler(name) {
				return fmt.Errorf("extension %q: invalid or reserved handler name", d.Name)
			}
			if handlers[name] {
				return fmt.Errorf("duplicate extension handler %q", name)
			}
			if i > 0 && name < d.Handlers[i-1] {
				return fmt.Errorf("extension %q: expected sorted handlers", d.Name)
			}
			handlers[name] = true
		}
	}
	return nil
}
