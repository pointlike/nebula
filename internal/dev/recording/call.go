package recording

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// Call is one logical request, independent of how many physical attempts ran.
// Timers and signals record the relative wait rather than an input digest.
type Call struct {
	engine.Invocation
	InputHash string
	Attempts  int

	retry    *engine.Retry
	recovery string
	options  *scheduler.Options
	delayMs  int64
	key      string
}

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// DeclarationDifference compares the entire declaration, including pipeline
// and join nodes which never issue a command of their own.
func DeclarationDifference(want, got engine.Invocation) string {
	switch {
	case want.ID != got.ID:
		return "invocation ID changed"
	case want.Kind != got.Kind:
		return "invocation kind changed"
	case want.Handler != got.Handler:
		return "handler changed"
	case want.Name != got.Name:
		return "name changed"
	case want.Parent != got.Parent || !slices.Equal(want.Data, got.Data) || !slices.Equal(want.Control, got.Control):
		return "dependency graph changed"
	}
	return ""
}

// Difference returns only public reasons. In particular, never quote command
// arguments, signal keys, placement details or text from a recorded error.
func (c Call) Difference(inv engine.Invocation, cmd engine.Command) string {
	if reason := DeclarationDifference(c.Invocation, inv); reason != "" {
		return reason
	}
	switch {
	case c.ID != cmd.ID:
		return "invocation ID changed"
	case c.retry != cmd.Retry && (c.retry == nil || cmd.Retry == nil || *c.retry != *cmd.Retry):
		return "retry policy changed"
	case c.recovery != cmd.Recovery:
		return "recovery policy changed"
	case !samePlacement(c.options, cmd.Options):
		return "placement changed"
	}
	switch c.Kind {
	case "timer":
		var ms *int64
		if json.Unmarshal(cmd.Input, &ms) != nil || ms == nil || *ms != c.delayMs {
			return "timer duration changed"
		}
	case "signal":
		var wait struct {
			Key       string `json:"key"`
			TimeoutMs *int64 `json:"timeoutMs"`
		}
		if !utf8.Valid(cmd.Input) || json.Unmarshal(cmd.Input, &wait) != nil || wait.Key != c.key {
			return "signal key changed"
		}
		if wait.TimeoutMs == nil || *wait.TimeoutMs != c.delayMs {
			return "signal timeout changed"
		}
	case "child":
		if digest(cmd.Input) != c.InputHash {
			return "child request changed"
		}
	case "step":
		if digest(cmd.Input) != c.InputHash {
			return "input digest changed"
		}
	default:
		return "unsupported request"
	}
	return ""
}

// The engine pins an environment after the VM requests it. Strip only that
// host decision; all authored fields, including file bindings, must match.
func samePlacement(a, b *scheduler.Options) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := *a, *b
	if x.Environment != nil && y.Environment != nil {
		left, right := *x.Environment, *y.Environment
		left.Pin, right.Pin = nil, nil
		x.Environment, y.Environment = &left, &right
	}
	return x.Equal(y)
}
