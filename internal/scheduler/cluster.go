package scheduler

import (
	"cmp"
	"container/heap"
	"slices"
)

// QueuePage requests ready tickets for one queue. An empty queue name
// requests inventory only. Selection is independent of the visible page.
type QueuePage struct {
	Queue       string
	Offset      int
	Limit       int
	SelectedRun string
	Invocation  int
	Attempt     int
}

// InspectCluster keeps all leases and queue totals in the same snapshot.
// Dispatching leases count as waiting in queue inventory but are already
// present in Active, so Total and the page count ready tickets only.
func (s *Scheduler) InspectCluster(page QueuePage) Snapshot {
	result, _ := s.InspectProjected(page, false)
	return result
}

// InspectProjected optionally captures the same instant for a bounded
// projection of the selected queue, including competition outside its page.
func (s *Scheduler) InspectProjected(page QueuePage, project bool) (Snapshot, *Projection) {
	s.mu.Lock()
	now := s.now().UnixMicro()
	var projection *Projection
	result := s.snapshot("", now, true)
	result.At, result.Total, result.Waiting = now, s.waiting, []Work{}
	if page.Queue != "" {
		result.Total = 0
		q := s.queues[page.Queue]
		if project && q != nil && !q.paused && (q.activeRuns > 0 || q.waiting > 0) {
			projection = s.projection(now)
		}
		if q != nil && q.waiting > 0 {
			result.Total = q.waiting
			held := s.heldAgent()
			result.Waiting = s.readyPage(page, q, now, held)
			if t := s.selected(page, q); t != nil {
				reason, _ := s.reason(t, held)
				w := t.work(now, "", reason)
				w.Step, w.Blocked = t.Step, s.blockers(t, held, w.Reason)
				result.Selected = &w
			}
		}
	}
	s.mu.Unlock()
	result.sortInventory()
	return result, projection
}

func (s *Scheduler) selected(p QueuePage, q *queue) *ticket {
	r := s.runs[p.SelectedRun]
	if r == nil || r.queue != q || r.session == nil || p.Invocation < 1 || p.Attempt < 1 {
		return nil
	}
	for ready := r.session.ready; len(ready) > 0; {
		n := ready[0].remaining
		batch := ready[:n]
		ready = ready[n:]
		// A wide fan-out normally has increasing invocation IDs. Backfill
		// leaves gaps but preserves that ordering.
		if !batch[0].unordered {
			i, ok := slices.BinarySearchFunc(batch, p.Invocation, func(t *ticket, id int) int {
				return cmp.Compare(t.Invocation, id)
			})
			if !ok {
				continue
			}
			batch = batch[i : i+1]
		}
		for _, t := range batch {
			if t.Invocation == p.Invocation && t.Attempt == p.Attempt {
				return t
			}
		}
	}
	return nil
}

func (s *Scheduler) readyPage(p QueuePage, q *queue, now int64, held *runner) []Work {
	offset := max(0, p.Offset)
	if offset >= q.waiting {
		return []Work{}
	}
	if p.Limit <= 0 {
		p.Limit = 50
	}
	count := min(p.Limit, 200, q.waiting-offset)

	// Most runs contribute one ordered stream. Recovery can append older
	// tickets, so split there.
	var streams readyStreams
	for _, r := range s.runs {
		if r.queue != q || r.session == nil {
			continue
		}
		for ready := r.session.ready; len(ready) > 0; {
			n := r.session.orderedPrefix(ready)
			streams = append(streams, ready[:n])
			ready = ready[n:]
		}
	}
	heap.Init(&streams)
	out := make([]Work, 0, count)
	for len(streams) > 0 {
		batch := streams.take()
		if offset >= len(batch) {
			offset -= len(batch)
			continue
		}
		batch, offset = batch[offset:], 0
		for len(batch) > 0 {
			t := batch[0]
			reason, width := s.reason(t, held)
			n := min(width, len(batch), count-len(out))
			for _, sibling := range batch[:n] {
				w := sibling.work(now, "", reason)
				w.Step = sibling.Step
				out = append(out, w)
			}
			if len(out) == count {
				return out
			}
			batch = batch[n:]
		}
	}
	return out
}

// Merge by time, then run ID and original submission order. Only the
// streams' slice headers move; the scheduler's FIFO is never rearranged.
type readyStreams [][]*ticket

func (h readyStreams) Len() int      { return len(h) }
func (h readyStreams) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h readyStreams) Less(i, j int) bool {
	a, b := h[i][0], h[j][0]
	return cmp.Or(cmp.Compare(a.QueuedAt, b.QueuedAt), cmp.Compare(a.owner.run.id, b.owner.run.id), cmp.Compare(a.seq, b.seq)) < 0
}
func (h *readyStreams) Push(x any) { *h = append(*h, x.([]*ticket)) }
func (h *readyStreams) Pop() any {
	last := len(*h) - 1
	stream := (*h)[last]
	*h = (*h)[:last]
	return stream
}

func (h *readyStreams) take() []*ticket {
	first := (*h)[0]
	n := first[0].remaining
	if len(*h) == 1 || n == len(first) {
		return heap.Pop(h).([]*ticket)
	}
	(*h)[0] = first[n:]
	heap.Fix(h, 0)
	return first[:n]
}
