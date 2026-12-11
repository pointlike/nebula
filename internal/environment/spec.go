// Package environment defines the portable execution contract. It has no
// dependency on a runtime, a registry client, or a particular scheduler.
package environment

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Spec is the author's request. Only the execution owner may attach a Pin.
type Spec struct {
	Name    string `json:"name"`
	Image   string `json:"image"`
	Network string `json:"network"`
	Pin     *Pin   `json:"pin,omitempty"`
}

// Version 1 containers use a read-only root, an isolated writable workspace,
// temporary scratch space, no added privileges and no Linux capabilities.
// The runtime CLI is an implementation detail of the agent.
type Pin struct {
	Version  int    `json:"version"`
	Executor string `json:"executor"`
	Image    string `json:"image,omitempty"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Network  string `json:"network,omitempty"`
}

func (s Spec) Equal(other Spec) bool {
	return s.Name == other.Name && s.Image == other.Image && s.Network == other.Network &&
		(s.Pin == other.Pin || s.Pin != nil && other.Pin != nil && *s.Pin == *other.Pin)
}

const (
	component = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
	label     = `[a-z0-9]+(?:-+[a-z0-9]+)*`
)

var (
	name     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)
	platform = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,31}$`)
	registry = regexp.MustCompile(`^` + label + `(?:\.` + label + `)*(?::[0-9]+)?$`)
	image    = regexp.MustCompile(`^` + component + `(?:/` + component + `)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|@sha256:[a-f0-9]{64})?$`)
	digest   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

func ValidName(value string) bool { return name.MatchString(value) }

// A dotted first component is always a registry. Don't allow an invalid
// hostname to pass validation as an otherwise legal repository path.
func validImage(ref string) bool {
	if len(ref) > 512 {
		return false
	}
	if first, path, slash := strings.Cut(ref, "/"); slash && strings.ContainsAny(first, ".:") {
		if !registry.MatchString(first) {
			return false
		}
		ref = path
	}
	return image.MatchString(ref)
}

// Repository makes short names unambiguous across Docker and Podman. Tags
// and digests never affect the choice of registry or repository.
func Repository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		ref = ref[:i]
	}
	first, path, slash := strings.Cut(ref, "/")
	if !slash || first != "localhost" && !strings.ContainsAny(first, ".:") {
		first, path = "docker.io", ref
	}
	if first == "index.docker.io" {
		first = "docker.io"
	}
	if first == "docker.io" && !strings.Contains(path, "/") {
		path = "library/" + path
	}
	return first + "/" + path
}

func (s Spec) Validate() error {
	if !ValidName(s.Name) {
		return errors.New("invalid environment name")
	}
	if !validImage(s.Image) || len(Repository(s.Image)) > 255 {
		return fmt.Errorf("environment %q: expected an OCI image name, tag or sha256 digest", s.Name)
	}
	if s.Network != "none" && s.Network != "bridge" {
		return fmt.Errorf("environment %q: expected network none or bridge", s.Name)
	}
	p := s.Pin
	if p == nil {
		return nil
	}
	if p.Version == 1 && platform.MatchString(p.OS) && platform.MatchString(p.Arch) {
		switch p.Executor {
		case "host":
			if p.Image == "" && p.Network == "" {
				return nil
			}
		case "container":
			_, want, _ := strings.Cut(s.Image, "@")
			repo, got, ok := strings.Cut(p.Image, "@")
			// A worker must never apply its own short-name search rules.
			if p.OS == "linux" && s.Network == p.Network && ok && (want == "" || want == got) &&
				repo == Repository(s.Image) && digest.MatchString(got) {
				return nil
			}
		}
	}
	return fmt.Errorf("environment %q: incompatible execution pin", s.Name)
}

func (s Spec) CheckPin() error {
	if s.Pin == nil {
		return fmt.Errorf("environment %q: missing execution pin", s.Name)
	}
	return s.Validate()
}
