package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

var ErrConflict = errors.New("configuration conflict")

func GrantKey(g Grant) string {
	return "grants/" + g.Subject + " " + g.Role + " " + g.Scope
}

func removable(key string) bool {
	kind, id, _ := strings.Cut(key, "/")
	switch kind {
	case "projects":
		return identifier.MatchString(id)
	case "grants":
		subject, rest, _ := strings.Cut(id, " ")
		role, scope, _ := strings.Cut(rest, " ")
		return validGrant(Grant{subject, role, scope})
	}
	return false
}

// Use one key space for comparisons, ownership and removals. Each value is
// the complete typed resource; only named resources enter the requested set.
type resources map[string]any

func inventory(c Config) resources {
	items := make(resources, len(c.Queues)+len(c.Pools)+len(c.Projects)+len(c.Grants)+2)
	for id, q := range c.Queues {
		items["queues/"+id] = q
	}
	for id, p := range c.Pools {
		items["pools/"+id] = p
	}
	for id, p := range c.Projects {
		p.AllowedQueues = sorted(p.AllowedQueues)
		p.AllowedPools = sorted(p.AllowedPools)
		items["projects/"+id] = p
	}
	for _, g := range c.Grants {
		items[GrantKey(g)] = g
	}
	if c.Settings != nil {
		items["settings"] = *c.Settings
	}
	if c.Retention != nil {
		items["retention"] = *c.Retention
	}
	return items
}

func sorted(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// Materialize independent copies for the reviewable request and the snapshot
// that may later be published. Neither aliases mutable data in the inputs.
func (items resources) config() Config {
	var c Config
	for _, key := range slices.Sorted(maps.Keys(items)) {
		_, id, _ := strings.Cut(key, "/")
		switch v := items[key].(type) {
		case Queue:
			if c.Queues == nil {
				c.Queues = make(map[string]Queue)
			}
			c.Queues[id] = v
		case Pool:
			if c.Pools == nil {
				c.Pools = make(map[string]Pool)
			}
			c.Pools[id] = v
		case Project:
			if c.Projects == nil {
				c.Projects = make(map[string]Project)
			}
			v.AllowedQueues = slices.Clone(v.AllowedQueues)
			v.AllowedPools = slices.Clone(v.AllowedPools)
			c.Projects[id] = v
		case Grant:
			c.Grants = append(c.Grants, v)
		case Settings:
			if v.PreemptForCritical != nil {
				v.PreemptForCritical = new(*v.PreemptForCritical)
			}
			c.Settings = &v
		case Retention:
			c.Retention = &v
		}
	}
	return c
}

func valueJSON(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	data, _ := json.Marshal(v) // Validated resources are plain JSON data.
	return data
}

func archived(v any) bool {
	switch t := v.(type) {
	case Queue:
		return t.Archived
	case Pool:
		return t.Archived
	}
	return false
}

// Build computes a complete candidate without writing to the database. A
// manual resource must be adopted even if the declared values already match.
func Build(current State, req Request) (Plan, State, error) {
	if req.Owner != "" && !identifier.MatchString(req.Owner) {
		return Plan{}, State{}, errors.New("invalid configuration owner")
	}
	if req.Adopt && req.Owner == "" {
		return Plan{}, State{}, fmt.Errorf("%w: adoption requires a manifest owner", ErrConflict)
	}
	if err := Validate(req.Config); err != nil {
		return Plan{}, State{}, err
	}
	desired := inventory(req.Config)
	req.Config = desired.config()
	req.Remove = sorted(req.Remove)
	for _, key := range req.Remove {
		if !removable(key) {
			return Plan{}, State{}, fmt.Errorf("cannot remove %.300q: only grants and project policies may be removed", key)
		}
		if _, ok := desired[key]; ok {
			return Plan{}, State{}, fmt.Errorf("duplicate declaration or removal of %s", key)
		}
		desired[key] = nil
	}

	items := inventory(current.Config)
	next := State{ID: current.ID, Version: current.Version, Owners: make(map[string]string, len(current.Owners))}
	maps.Copy(next.Owners, current.Owners)
	plan := Plan{Version: current.Version, Request: req, Changes: []Change{}}
	for _, key := range slices.Sorted(maps.Keys(desired)) {
		before, after := items[key], desired[key]
		owner := current.Owners[key]
		if owner != "" && owner != req.Owner {
			return Plan{}, State{}, fmt.Errorf("%w: %s is managed by %q", ErrConflict, key, owner)
		}
		adopting := before != nil && owner == "" && req.Owner != ""
		if adopting && !req.Adopt {
			return Plan{}, State{}, fmt.Errorf("%w: %s is manual; explicitly adopt it first", ErrConflict, key)
		}

		change := Change{Key: key, Before: valueJSON(before), After: valueJSON(after)}
		switch {
		case !adopting && bytes.Equal(change.Before, change.After):
			continue
		case after == nil:
			change.Action = "remove"
		case before == nil:
			change.Action = "create"
		case adopting:
			change.Action = "adopt"
		case !archived(before) && archived(after):
			change.Action = "archive"
		case archived(before) && !archived(after):
			change.Action = "unarchive"
		default:
			change.Action = "update"
		}
		plan.Changes = append(plan.Changes, change)
		if after == nil {
			delete(items, key)
			delete(next.Owners, key)
		} else {
			items[key] = after
			if req.Owner != "" {
				next.Owners[key] = req.Owner
			}
		}
	}
	next.Config = items.config()
	if err := references(next.Config); err != nil {
		return Plan{}, State{}, err
	}
	if len(plan.Changes) > 0 {
		next.Version++
	}
	plan.Digest = digest(current.ID, plan)
	return plan, next, nil
}

func digest(id string, p Plan) string {
	p.Digest = ""
	data, err := json.Marshal(struct {
		ID string
		Plan
	}{id, p})
	if err != nil {
		return "" // Malformed raw Before or After in an untrusted plan.
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Verify binds both the reviewed request and the displayed changes to this
// installation. Replanning also detects touched grants edited via access
// without an admin version bump. Never execute client-supplied changes.
func Verify(current State, plan Plan) (State, error) {
	if current.Version != plan.Version {
		return State{}, fmt.Errorf("%w: stale plan version %d (current %d)", ErrConflict, plan.Version, current.Version)
	}
	if plan.Digest == "" || digest(current.ID, plan) != plan.Digest {
		return State{}, fmt.Errorf("%w: modified plan or different installation", ErrConflict)
	}
	expected, next, err := Build(current, plan.Request)
	if err != nil {
		return State{}, err
	}
	if plan.Digest != expected.Digest {
		return State{}, fmt.Errorf("%w: changes differ from the reviewed plan", ErrConflict)
	}
	return next, nil
}
