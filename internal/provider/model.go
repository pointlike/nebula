// Package provider implements a private, worker-local credential protocol.
package provider

import (
	"encoding/json"
	"time"

	"nebula/internal/extension"
)

type Client struct {
	Bundle  *extension.Bundle
	Name    string
	Config  json.RawMessage
	Env     []string // explicitly granted host variable names
	Timeout time.Duration
}

type Selector struct {
	Ref   string `json:"ref"`
	Field string `json:"field,omitempty"`
}

// Result is private to the worker. It is never a step result or receipt.
type Result struct {
	Value     []byte    `json:"value,omitempty"`
	Version   string    `json:"version,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
	Lease     string    `json:"lease,omitempty"`
}

const MaxValue = 64 << 10
