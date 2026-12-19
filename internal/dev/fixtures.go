// Package dev runs edited orchestration against a read-only recording and
// explicit fixtures. It has no executor, grants, or connection to a scheduler.
package dev

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"nebula/internal/dev/recording"
	"nebula/internal/engine"
)

// A step error may include a process exit code. An explicit JSON null is a successful output.
type Reply struct {
	AtMs     int64           `json:"-"` // virtual arrival of an interactive response
	Output   json.RawMessage `json:"output,omitempty"`
	Error    string          `json:"error,omitempty"`
	ExitCode *int            `json:"exitCode,omitempty"`
	Timeout  bool            `json:"timeout,omitempty"`
	Missing  bool            `json:"missing,omitempty"`
}

type Fixtures struct {
	Input  json.RawMessage
	groups map[string]map[string]sequence
}

type sequence struct {
	repeat  bool
	replies []Reply
}

// Decode the structural levels separately. Neither duplicate keys nor
// case-insensitive struct field matching should silently change a scenario.
func object(data []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		name := token.(string)
		if fields[name] != nil {
			return nil, fmt.Errorf("duplicate field %q", name)
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return nil, err
		}
		fields[name] = raw
	}
	return fields, nil
}

func ParseFixtures(data []byte) (Fixtures, error) {
	var f Fixtures
	if !json.Valid(data) {
		return f, errors.New("expected valid JSON fixtures")
	}
	root, err := object(data)
	if err != nil {
		return f, err
	}
	f.Input = root["input"]
	delete(root, "input")
	f.groups = make(map[string]map[string]sequence)
	for group, raw := range root {
		if group != "steps" && group != "signals" && group != "children" {
			return f, fmt.Errorf("unknown fixture field %q", group)
		}
		items, err := object(raw)
		if err != nil {
			return f, fmt.Errorf("%s: %w", group, err)
		}
		entries := map[string]sequence{}
		for name, value := range items {
			if strings.TrimSpace(name) == "" {
				return f, fmt.Errorf("%s: expected a nonempty name", group)
			}
			seq := sequence{repeat: value[0] != '['}
			list := []json.RawMessage{value}
			if !seq.repeat {
				if json.Unmarshal(value, &list) != nil || len(list) == 0 {
					return f, fmt.Errorf("%s[%q]: expected a nonempty reply sequence", group, name)
				}
			}
			for i, raw := range list {
				m, err := object(raw)
				if err != nil {
					return f, fmt.Errorf("%s[%q] reply %d: %w", group, name, i+1, err)
				}
				r := Reply{Output: m["output"], Missing: string(m["missing"]) == "true", Timeout: group == "signals" && string(m["timeout"]) == "true"}
				if code, ok := m["exitCode"]; ok {
					if group != "steps" || m["error"] == nil || json.Unmarshal(code, &r.ExitCode) != nil ||
						r.ExitCode == nil || *r.ExitCode < 1 || *r.ExitCode > 255 {
						return f, fmt.Errorf("%s[%q] reply %d: expected a step error with an integer exitCode from 1 to 255", group, name, i+1)
					}
					delete(m, "exitCode")
				}
				if len(m) != 1 || (r.Output == nil && !r.Missing && !r.Timeout && (json.Unmarshal(m["error"], &r.Error) != nil || r.Error == "")) {
					return f, fmt.Errorf("%s[%q] reply %d: supply exactly one output, nonempty error, missing: true or (signals only) timeout: true", group, name, i+1)
				}
				seq.replies = append(seq.replies, r)
			}
			entries[name] = seq
		}
		f.groups[group] = entries
	}
	return f, nil
}

func groupFor(kind string) string {
	switch kind {
	case "child":
		return "children"
	case "signal":
		return "signals"
	default:
		return "steps"
	}
}

type key struct{ group, name string }

func (f Fixtures) next(v engine.Invocation, cursors map[key]int) (Reply, bool) {
	k := key{groupFor(v.Kind), v.Name}
	items := f.groups[k.group]
	seq, ok := items[k.name]
	if !ok && v.Handler != "" {
		k.name = v.Handler
		seq, ok = items[k.name]
	}
	if !ok {
		return Reply{}, false
	}
	if seq.repeat {
		return seq.replies[0], true
	}
	i := cursors[k]
	if i >= len(seq.replies) {
		return Reply{Missing: true}, true
	}
	cursors[k]++
	return seq.replies[i], true
}

// Export keeps public invocation names and dispatch order only. Never copy
// arbitrary values, exception messages, signal keys, arguments or digests.
func Export(t *recording.Tape) ([]byte, error) {
	byID := make(map[engine.ID]Reply)
	for _, batch := range t.Deliveries {
		for _, result := range batch {
			r := Reply{Missing: true}
			switch {
			case result.Error != "":
				r = Reply{Error: "simulated failure"}
			case t.Calls[result.Invocation].Kind == "signal":
				var signal struct{ Status string }
				if json.Unmarshal(result.Output, &signal) == nil && signal.Status == "timeout" {
					r = Reply{Timeout: true}
				}
			case string(result.Output) == "null":
				r = Reply{Output: json.RawMessage("null")}
			}
			byID[result.Invocation] = r
		}
	}
	out := make(map[string]map[string][]Reply)
	for _, id := range t.Order {
		v := t.Calls[id]
		if v.Kind == "timer" {
			continue
		}
		group := groupFor(v.Kind)
		if out[group] == nil {
			out[group] = make(map[string][]Reply)
		}
		r, ok := byID[id]
		if !ok {
			r.Missing = true
		}
		out[group][v.Name] = append(out[group][v.Name], r)
	}
	return json.MarshalIndent(out, "", "  ")
}
