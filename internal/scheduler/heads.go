package scheduler

import "container/heap"

// Each queue groups one set of equal-priority runs with no active leases
// and equivalent first tickets. Until aging can differentiate them, the
// least recently served run wins, with submission order breaking ties.
type heads []*Session

func (h heads) Len() int { return len(h) }
func (h heads) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.run.last != b.run.last {
		return a.run.last < b.run.last
	}
	return a.ready[0].seq < b.ready[0].seq
}
func (h heads) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *heads) Push(v any) {
	c := v.(*Session)
	c.list, c.index = h, len(*h)
	*h = append(*h, c)
}
func (h *heads) Pop() any {
	last := len(*h) - 1
	c := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	c.list = nil
	return c
}

// Low and normal can be overtaken by a later submission with recovered
// age. The oldest waiting batch bounds the age of every other head.
func (c *Session) canBeOvertaken(now int64) bool {
	p := c.ready[0].priority(now)
	return p > 0 && p < 3 && c.s.batches[0].queuedAt <= now-ageInterval.Microseconds()
}

// A waiting session is either in its queue's heap or in the unordered
// fallback list. Active runs need individual checks for run and queue caps.
func (c *Session) indexReady() {
	s, r := c.s, c.run
	if c.list == &s.others {
		if r.active != 0 && len(c.ready) != 0 {
			return
		}
		s.others.Swap(c.index, len(s.others)-1)
		s.others.Pop()
	} else if c.list != nil {
		heap.Remove(c.list, c.index)
	}
	if len(c.ready) == 0 {
		return
	}
	h := r.queue.heads
	if r.active != 0 {
		s.others.Push(c)
		return
	}
	if len(h) != 0 {
		first := h[0]
		if r.priority != first.run.priority || !c.ready[0].equivalent(first.ready[0]) || !r.scope.equal(first.run.scope) {
			s.others.Push(c)
			return
		}
		// Share immutable scopes so subsequent rotations compare pointers.
		r.scope = first.run.scope
	}
	heap.Push(&r.queue.heads, c)
}
