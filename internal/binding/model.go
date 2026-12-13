// Package binding describes logical dependencies. These public values may be
// scheduled and journaled; provider configuration and credentials may not.
package binding

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

type Request struct {
	Env  string `json:"env"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"` // empty for an opaque secret
}

type Capability struct {
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Digest string `json:"digest"`
}

const (
	MaxCapabilities = 256
	MaxRequests     = 16
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
var typeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}/v[1-9][0-9]{0,5}$`)
var envRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
var digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidName(name string) bool { return nameRE.MatchString(name) }
func ValidType(t string) bool    { return typeRE.MatchString(t) }
func ValidEnv(env string) bool   { return envRE.MatchString(env) }

func (r Request) Scope() string {
	if r.Type == "" {
		return "secret:" + r.Name
	}
	return "resource:" + r.Name
}

// Require canonical order so that placement and replay can compare requests
// without allocating or sorting per attempt.
func Validate(req []Request) error {
	if len(req) > MaxRequests {
		return errors.New("too many binding requests")
	}
	for i, r := range req {
		if !ValidName(r.Name) || r.Type != "" && !ValidType(r.Type) || !ValidEnv(r.Env) || i > 0 && req[i-1].Env >= r.Env {
			return errors.New("invalid or duplicate binding request")
		}
		switch strings.ToUpper(r.Env) {
		case "PATH", "HOME", "TMPDIR", "TRACEPARENT", "NEBULA_IDEMPOTENCY_KEY":
			return errors.New("reserved binding environment name")
		}
	}
	return nil
}

func Supports(handler string) bool {
	namespace, _, ok := strings.Cut(handler, ".")
	return handler == "exec" || ok && !strings.EqualFold(namespace, "workspace") && !strings.EqualFold(namespace, "nebula")
}

func ValidateCapabilities(caps []Capability) error {
	if len(caps) > MaxCapabilities {
		return errors.New("too many bindings")
	}
	for i, c := range caps {
		if !ValidName(c.Name) || c.Type != "" && !ValidType(c.Type) || !digestRE.MatchString(c.Digest) || i > 0 && caps[i-1].Name >= c.Name {
			return errors.New("invalid or duplicate binding capability")
		}
	}
	return nil
}

func Find(caps []Capability, name string) (Capability, bool) {
	i, ok := slices.BinarySearchFunc(caps, name, func(c Capability, name string) int {
		return strings.Compare(c.Name, name)
	})
	if ok {
		return caps[i], true
	}
	return Capability{}, false
}

// Matches assumes the executor's advertised pins have already been filtered
// against the coordinating process's exact grants.
func Matches(caps []Capability, req []Request) bool {
	for _, r := range req {
		if c, ok := Find(caps, r.Name); !ok || c.Type != r.Type {
			return false
		}
	}
	return true
}
