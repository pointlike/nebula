package engine

import (
	"errors"
	"fmt"

	"nebula/internal/scheduler"
)

// Scope provides additional step handlers for one pipeline invocation.
// Factories only allocate bookkeeping; work belongs in the handlers. The
// scheduler owns the scope and never dispatches two of its handlers at once.
type Scope struct {
	Steps Registry
	Close func() error

	busy     ID
	affinity scheduler.Affinity
	agent    string
}

type scopes map[ID]*Scope

// A rejected branch can settle before an outstanding handler finishes.
// The scope is then closed to new work, but must keep its resources until
// the handler returns or the pool drains.
func (j *journal) releaseScopes(s scopes, results []Result, settled []Settlement) error {
	if j.replaying() {
		// Replay has no live resources. Restore a recorded host failure
		// before allowing the next dispatch; the journal still checks the turn.
		event := &j.past[j.version]
		if event.Kind == Finished && event.Issue != nil && event.Issue.Kind == "cleanup" {
			return errors.New(event.Failure)
		}
		return nil
	}
	if len(s) == 0 {
		return nil
	}
	nodes := j.trace.Nodes
	var err error
	for _, result := range results {
		id := nodes[result.Invocation-1].Parent
		if scope := s[id]; scope != nil && scope.busy == result.Invocation {
			scope.busy = 0
			if nodes[id-1].Status != "pending" {
				err = errors.Join(err, scope.Close())
				delete(s, id)
			}
		}
	}
	for _, end := range settled {
		if scope := s[end.ID]; scope != nil && scope.busy == 0 {
			err = errors.Join(err, scope.Close())
			delete(s, end.ID)
		}
	}
	return err
}

// Called after the worker pool has drained, including on cancellation,
// interrupted orchestration or a failed history write.
func (s scopes) close() error {
	var err error
	for _, scope := range s {
		err = errors.Join(err, scope.Close())
	}
	return err
}

func settledIDs(settled []Settlement) map[ID]bool {
	closed := make(map[ID]bool, len(settled))
	for _, s := range settled {
		closed[s.ID] = true
	}
	return closed
}

// A tagged pipeline owns ephemeral state once it has run a scoped handler.
// Check the boundary just once, before committing any new dispatch, even
// one in a different branch. A last recorded result can close its scope in
// the same turn that releases new work.
func (s *execution) checkResume(settled []Settlement) error {
	// A fully recorded replay needs no inbox. Check at the boundary
	// before allowing recovered physical work to start.
	if len(s.trace.signals) != 0 && s.run.Signals == nil {
		return errSignalReader
	}
	if s.trace.children != 0 && s.run.Children == nil {
		return errChildRunner
	}
	nodes := s.trace.Nodes
	closed := settledIDs(settled)
	for i := range nodes {
		n := &nodes[i]
		if n.Parent == 0 || n.Attempts == 0 || n.Status == Ready {
			continue
		}
		parent := &nodes[n.Parent-1]
		if parent.Handler != "" && parent.Status == "pending" && !closed[parent.ID] && s.run.Steps[n.target()] == nil {
			return fmt.Errorf("cannot resume: %s scope %d lost its mutable state after %q; start a new run with a new run ID", parent.Handler, parent.ID, n.Name)
		}
	}
	return nil
}

// A command and its parent may have been declared in an earlier turn
// while waiting for inputs, or in this one.
func invocation(nodes []Node, added []Invocation, id ID) *Invocation {
	if id > 0 && int(id) <= len(nodes) {
		return &nodes[id-1].Invocation
	}
	if i := int(id) - 1 - len(nodes); i >= 0 && i < len(added) && added[i].ID == id {
		return &added[i]
	}
	return nil
}

func (r *Run) bind(nodes []Node, added []Invocation, closed map[ID]bool, step *Invocation) error {
	parent := invocation(nodes, added, step.Parent)
	if parent == nil || parent.Kind != "pipeline" || r.Scopes[parent.Handler] == nil {
		return fmt.Errorf("step %q is not registered for this run", step.target())
	}
	if int(parent.ID) <= len(nodes) && nodes[parent.ID-1].Status != "pending" {
		return fmt.Errorf("%s scope %d is closed", parent.Handler, parent.ID)
	}
	if closed[parent.ID] {
		return fmt.Errorf("%s scope %d returned with unjoined work", parent.Handler, parent.ID)
	}
	scope := r.active[parent.ID]
	if scope == nil {
		scope = r.Scopes[parent.Handler]()
		r.active[parent.ID] = scope
	}
	if scope.Steps[step.target()] == nil {
		return fmt.Errorf("step %q is not registered for this run", step.target())
	}
	if scope.busy != 0 {
		return fmt.Errorf("overlapping operations in %s scope %d", parent.Handler, parent.ID)
	}
	scope.busy = step.ID
	return nil
}

func (r *Run) handler(node *Node) Handler {
	name := node.target()
	if h := r.Steps[name]; h != nil {
		return h
	}
	return r.active[node.Parent].Steps[name]
}
