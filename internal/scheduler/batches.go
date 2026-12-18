package scheduler

import "container/heap"

// Backfill can remove work out of order, and recovery can resubmit older
// work behind newer requests. Index submission times, not individual tickets:
// a wide fan-out normally needs just one heap entry. This also shares the
// session pointer and grant watermark among siblings to keep tickets small.
type readyBatch struct {
	owner     *Session
	queuedAt  int64
	after     uint64
	remaining int
	index     int
	unordered bool // retries can arrive out of invocation order
}

// orderedPrefix returns the length of the next chronological slice of
// ready work. Normally that's the whole session, regardless of turn count.
// Backfill preserves the order and contiguity of every timestamp batch.
func (c *Session) orderedPrefix(ready []*ticket) int {
	if !c.backdated {
		return len(ready)
	}
	n := ready[0].remaining
	for n < len(ready) && ready[n-1].QueuedAt <= ready[n].QueuedAt {
		n += ready[n].remaining
	}
	return n
}

type readyBatches []*readyBatch

func (h readyBatches) Len() int           { return len(h) }
func (h readyBatches) Less(i, j int) bool { return h[i].queuedAt < h[j].queuedAt }
func (h readyBatches) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *readyBatches) Push(x any) {
	b := x.(*readyBatch)
	b.index = len(*h)
	*h = append(*h, b)
}

func (h *readyBatches) Pop() any {
	last := len(*h) - 1
	b := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return b
}

func (s *Scheduler) dequeue(t *ticket) {
	if t.Affinity.held != nil {
		t.Affinity.runner.pinWaiters--
	}
	b := t.readyBatch
	b.remaining--
	if b.remaining == 0 {
		heap.Remove(&s.batches, b.index)
	}
}
