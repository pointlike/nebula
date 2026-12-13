package cluster

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	"nebula/internal/binding"
	"nebula/internal/scheduler"
)

type bindingList []binding.Capability

var errBindings = errors.New("invalid binding descriptors")

// Even 256 maximum-length public descriptors fit in 64 KiB. Never
// interpret private provider configuration as an optional wire field.
func (list *bindingList) UnmarshalJSON(data []byte) error {
	if len(data) > 64<<10 {
		return errBindings
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var caps []binding.Capability
	if d.Decode(&caps) != nil || caps == nil || binding.ValidateCapabilities(caps) != nil {
		return errBindings
	}
	*list = caps
	return nil
}

// Decode agent.bindings strictly without changing the scheduler's JSON
// model or making ordinary control frames pay for a second decode.
func (l *link) readHello() (frame, error) {
	var hello struct {
		frame
		Agent *struct {
			scheduler.Agent
			Bindings bindingList `json:"bindings"`
		} `json:"agent"`
	}
	if err := l.readInto(&hello); err != nil {
		return frame{}, err
	}
	if hello.Agent != nil {
		hello.frame.Agent = &hello.Agent.Agent
		hello.frame.Agent.Bindings = hello.Agent.Bindings
	}
	return hello.frame, nil
}

func (caps bindingList) covers(pins bindingList) bool {
	for _, pin := range pins {
		if c, ok := binding.Find(caps, pin.Name); !ok || c != pin {
			return false
		}
	}
	return true
}

// Freeze only the intersection. A locally installed provider is not a
// coordinator grant, and v5 has no way to require a pin on an offer.
func (h *Hub) matchBindings(advertised bindingList, version int) bindingList {
	if version < 6 || len(h.Bindings) == 0 {
		return nil
	}
	return slices.DeleteFunc(advertised, func(c binding.Capability) bool {
		want, ok := binding.Find(h.Bindings, c.Name)
		return !ok || c != want
	})
}

// Requests are ordered by environment variable. Pin each distinct binding
// once, in name order, even when several variables use the same binding.
func bindingPins(grants bindingList, req []binding.Request) (bindingList, bool) {
	if len(req) == 0 {
		return nil, true
	}
	pins := make(bindingList, len(req))
	for i, r := range req {
		c, ok := binding.Find(grants, r.Name)
		if !ok || c.Type != r.Type {
			return nil, false
		}
		pins[i] = c
	}
	slices.SortFunc(pins, func(a, b binding.Capability) int { return cmp.Compare(a.Name, b.Name) })
	return slices.Compact(pins), true
}

// A pre-bindings v6 coordinator can negotiate the same version. Require
// positive confirmation of the original pins before it may keep live work.
func (a *Agent) compatibleBindings(welcome frame) bool {
	if welcome.Version < 6 && len(welcome.BindingPins) != 0 || !bindingList(a.Info.Bindings).covers(welcome.BindingPins) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, j := range a.jobs {
		if j.running() && !welcome.BindingPins.covers(j.offer.BindingPins) &&
			(welcome.Resume || slices.Contains(welcome.Tokens, id)) {
			return false
		}
	}
	return true
}
