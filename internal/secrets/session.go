package secrets

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

	"nebula/internal/binding"
)

// Session owns one attempt's secret values and leases. The caller must Close
// it even if the attempt or its context has already been canceled.
type Session struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	requests  []binding.Request
	resources map[string]resource
	values    []value
	leases    []lease
	watchers  sync.WaitGroup
	once      sync.Once
	closeErr  error
}

type value struct {
	name string
	data []byte
}

// Acquire validates the entire request, including the expanded secret budget,
// before accessing any secret. Direct and nested aliases share one acquisition.
func (s *Store) Acquire(ctx context.Context, req []binding.Request) (*Session, error) {
	if err := binding.Validate(req); err != nil {
		return nil, err
	}
	if len(req) > 0 && (s == nil || !binding.Matches(s.caps, req)) {
		return nil, errors.New("binding unavailable or wrong type")
	}
	session := &Session{
		requests:  slices.Clone(req),
		resources: make(map[string]resource),
	}
	var names []string
	include := func(name string) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, r := range req {
		if r.Type == "" {
			include(r.Name)
		} else {
			res := s.resources[r.Name]
			session.resources[r.Name] = res
			for _, name := range slices.Sorted(maps.Values(res.Secrets)) {
				include(name)
			}
		}
		if len(names) > binding.MaxRequests {
			return nil, errors.New("too many distinct secrets requested")
		}
	}
	session.ctx, session.cancel = context.WithCancelCause(ctx)
	for _, name := range names {
		if err := session.acquire(s, name); err != nil {
			return nil, errors.Join(err, session.Close())
		}
	}
	if err := session.ctx.Err(); err != nil {
		return nil, errors.Join(err, session.Close())
	}
	return session, nil
}

// Context ends on parent cancellation, expiry, failed renewal or Close.
func (s *Session) Context() context.Context { return s.ctx }

// Values returns private copies for output redaction, including resource secrets.
func (s *Session) Values() [][]byte {
	out := make([][]byte, 0, len(s.values))
	for _, v := range s.values {
		out = append(out, bytes.Clone(v.data))
	}
	return out
}

// Close stops renewal before revoking, even when the parent was canceled.
func (s *Session) Close() error {
	s.once.Do(func() {
		s.cancel(nil)
		s.watchers.Wait()
		s.closeErr = s.revoke()
	})
	return s.closeErr
}
