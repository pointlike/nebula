package fleet

import (
	"nebula/internal/extension"
	"nebula/internal/simulation"
)

// ExtensionInfo joins one logical handler with its coordinator grant and
// every installed provider, including disconnected and incompatible ones.
type ExtensionInfo struct {
	Handler   string                `json:"handler"`
	Expected  *extension.Descriptor `json:"expected,omitempty"`
	Providers []Provider            `json:"providers"`
}

type Provider struct {
	Agent   string `json:"agent"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
	State   string `json:"state"`
}

type ExtensionRequest struct {
	Handler string   `json:"handler"`
	Agents  []string `json:"agents,omitempty"` // simulate removal here; default all providers
	Since   string   `json:"since,omitempty"`
}

type ExtensionImpact struct {
	ExtensionInfo
	Since     string              `json:"since"`
	Removed   []string            `json:"removed"`
	Pipelines []string            `json:"pipelines"`
	Stalled   []string            `json:"stalled"`
	Baseline  *simulation.Metrics `json:"baseline,omitempty"`
	Projected *simulation.Metrics `json:"projected,omitempty"`
	Warnings  []string            `json:"warnings,omitempty"`
}
