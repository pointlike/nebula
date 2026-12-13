package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"nebula/internal/environment"
	"nebula/internal/scheduler"
)

func (r *Run) grants() scheduler.Agent {
	return scheduler.Agent{Container: r.Container, Network: r.Network, ContainerOnly: r.ContainerOnly, Bindings: r.Bindings}
}

// Snapshot binding requests for pending work and retries. Only an environment
// pin comes from history; the journal compares every authored field exactly.
func (s *execution) prepareOptions(ctx context.Context, turn *Turn) error {
	grants := s.run.grants()
	turn.Commands = slices.Clone(turn.Commands) // The adapter can reuse its turn.
	waits := 0
	for i := range turn.Commands {
		cmd := &turn.Commands[i]
		step := invocation(s.trace.Nodes, turn.Invocations, cmd.ID)
		if step.isWait() {
			waits++ // Waits have no entries in the recorded attempt list.
			continue
		}
		if cmd.Options == nil || cmd.Options.Environment == nil && len(cmd.Options.Bindings) == 0 {
			continue
		}
		opt := cmd.Options.Clone()
		cmd.Options = &opt
		env := opt.Environment
		if env == nil {
			continue
		}
		bindings := s.trace.bindings()
		if prior := bindings.environments[env.Name]; prior != nil {
			env.Pin = prior.Pin
		} else if s.replaying() {
			e, index := &s.past[s.version], i-waits
			if e.Kind != Ready || index >= len(e.Attempts) || e.Attempts[index].Invocation != cmd.ID {
				return ErrDiverged
			}
			recorded := e.Attempts[index].Options
			if recorded == nil || recorded.Environment == nil || recorded.Environment.Pin == nil {
				return ErrDiverged
			}
			env.Pin = recorded.Environment.Pin
		} else {
			req := opt.Requires
			req.Labels = slices.Clone(req.Labels)
			pin, err := s.run.ResolveEnvironment(ctx, *env, req)
			if err != nil {
				return fmt.Errorf("resolve environment %q: %w", env.Name, err)
			}
			env.Pin = &pin
		}
		if err := bindings.bindEnvironment(env); err != nil {
			return err
		}
		if !s.replaying() {
			if err := opt.Validate(); err != nil {
				return fmt.Errorf("invocation %d: %w", cmd.ID, err)
			}
			if err := grants.CheckGrants(step.target(), env); err != nil {
				return fmt.Errorf("environment %q: %w", env.Name, err)
			}
		}
	}
	return nil
}

// The trace is also the run's pin table. Replaying a prefix reconstructs
// the same bindings before newly live commands (including after suspension).
func (b *bindings) bindEnvironment(env *environment.Spec) error {
	if b.environments == nil {
		b.environments = make(map[string]*environment.Spec)
	}
	if prior := b.environments[env.Name]; prior != nil {
		if !prior.Equal(*env) {
			return fmt.Errorf("conflicting definitions for environment %q", env.Name)
		}
		return nil
	}
	b.environments[env.Name] = env
	return nil
}

func (t *Trace) bindWorkspace(step *Invocation, opt *scheduler.Options) error {
	if step.target() != "workspace.exec" && step.target() != "workspace.snapshot" {
		return nil
	}
	var name string // The empty name identifies execution without an environment.
	if opt != nil && opt.Environment != nil {
		name = opt.Environment.Name
	}
	b := t.bindings()
	if b.workspaces == nil {
		b.workspaces = make(map[ID]string)
	}
	if prior, exists := b.workspaces[step.Parent]; exists && name != prior {
		return errors.New("workspace cannot change environment")
	}
	b.workspaces[step.Parent] = name
	return nil
}
