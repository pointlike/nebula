package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"nebula/internal/provider"
)

type lease struct {
	call   providerCall
	secret provider.Selector
	token  string
}

func (s *Session) acquire(store *Store, name string) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	src := store.secrets[name]
	var data []byte
	switch {
	case src.Env != "":
		raw := os.Getenv(src.Env)
		if len(raw) <= provider.MaxValue {
			data = []byte(raw)
		}
	case src.File != "":
		data, _ = readFile(src.File, provider.MaxValue)
	default:
		call := store.providers[src.Provider].call
		result, err := call(s.ctx, src.Mode, src.Selector, "")
		// If cancellation raced a valid reply, unwind the completed lease
		// along with any earlier ones without using its value.
		l := lease{call: call, secret: src.Selector, token: result.Lease}
		if l.token != "" {
			s.leases = append(s.leases, l)
		}
		if err != nil {
			// Client.Call returns only public diagnostics. Preserve the typed
			// provider code for workers without adding selectors or paths.
			return err
		}
		data = result.Value
		if !result.ExpiresAt.IsZero() {
			// Start immediately: a later acquisition may outlive this TTL.
			s.watchers.Go(func() { s.watch(l, result.ExpiresAt) })
		}
	}
	if len(data) == 0 {
		return fmt.Errorf("secret %q unavailable or invalid", name)
	}
	s.values = append(s.values, value{name, data})
	return nil
}

// Renew halfway through each TTL. Keep an independent expiry timer armed
// during the call, so a stalled provider cannot extend the attempt's life.
// Resolve-only values expire without renewal; a renewal never rotates data.
func (s *Session) watch(l lease, expiry time.Time) {
	for {
		ttl := time.Until(expiry)
		timer := time.AfterFunc(ttl, func() { s.cancel(errors.New("secret expired")) })
		if l.token == "" {
			<-s.ctx.Done()
			timer.Stop()
			return
		}
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-time.After(ttl / 2):
		}
		next, err := l.call(s.ctx, "renew", l.secret, l.token)
		if !timer.Stop() || !time.Now().Before(expiry) || err != nil || !next.ExpiresAt.After(expiry) {
			s.cancel(errors.New("secret renewal failed"))
			return
		}
		expiry = next.ExpiresAt
	}
}

// Budget the whole unwind independently of the attempt. Reserve time for
// earlier leases even if a later provider hangs or rejects its revoke.
func (s *Session) revoke() error {
	deadline := time.Now().Add(5 * time.Second)
	var failure error
	for i := len(s.leases) - 1; i >= 0; i-- {
		l := s.leases[i]
		ctx, cancel := context.WithTimeout(context.Background(), time.Until(deadline)/time.Duration(i+1))
		_, err := l.call(ctx, "revoke", l.secret, l.token)
		cancel()
		if err != nil {
			failure = errors.New("secret revocation failed")
		}
	}
	return failure
}
