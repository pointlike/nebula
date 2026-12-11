// Package groupcommit hands already queued writes to a single caller.
// The storage adapter owns the transaction and per-request error isolation.
package groupcommit

import "context"

type Writer[T any] struct {
	writing chan struct{}
	waiting chan *Request[T]
	limit   int
}

type Request[T any] struct {
	Value T
	Err   error
	size  int
	done  chan struct{}
}

func New[T any](limit int) Writer[T] {
	return Writer[T]{make(chan struct{}, 1), make(chan *Request[T]), limit}
}

// TryLock keeps the uncontended single-write path allocation-free.
func (w Writer[T]) TryLock() bool {
	select {
	case w.writing <- struct{}{}:
		return true
	default:
		return false
	}
}

func (w Writer[T]) Unlock() { <-w.writing }

// Join either takes the writer or hands off to it. Until claimed, a caller
// can cancel. Afterwards it must wait for the definitive transaction result.
// A commit error supersedes all per-request results.
func (w Writer[T]) Join(ctx context.Context, value T, size int, commit func([]*Request[T]) error) error {
	first := Request[T]{Value: value, size: size, done: make(chan struct{})}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case w.waiting <- &first:
		<-first.done
		return first.Err
	case w.writing <- struct{}{}:
		defer w.Unlock()
	}

	// No batching delay. One large request can exceed the soft 1 MiB cap.
	group := make([]*Request[T], 1, w.limit)
	group[0] = &first
drain:
	for len(group) < w.limit && size < 1<<20 {
		select {
		case next := <-w.waiting:
			group = append(group, next)
			size += next.size
		default:
			break drain
		}
	}
	err := commit(group)
	for _, r := range group {
		if err != nil {
			r.Err = err
		}
		close(r.done)
	}
	return first.Err
}
