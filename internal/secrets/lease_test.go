package secrets

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/binding"
	"nebula/internal/provider"
)

// Drive the real session clock without racing subprocess startup against a TTL.
func TestLeaseLifetime(t *testing.T) {
	for _, tc := range []struct {
		mode, outcome string
		wantTTL       time.Duration
		wantCalls     []string
	}{
		{"resolve", "expire", 10 * time.Second, []string{"resolve"}},
		{"acquire", "failed renewal", 5 * time.Second, []string{"acquire", "renew", "revoke"}},
		{"acquire", "stalled renewal", 10 * time.Second, []string{"acquire", "renew", "revoke"}},
		{"acquire", "extended then failed", 15 * time.Second, []string{"acquire", "renew", "renew", "revoke"}},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			s := load(t, strings.Replace(providerConfig, "acquire", tc.mode, 1), bundle(t, "unused"))
			synctest.Test(t, func(t *testing.T) {
				var calls []string
				g := s.providers["backup"]
				g.call = func(ctx context.Context, op string, sel provider.Selector, token string) (provider.Result, error) {
					calls = append(calls, op)
					if sel.Ref != "PRIVATE/key" || sel.Field != "pw" || ctx.Err() != nil {
						t.Errorf("bad selector or canceled call: %s", op)
					}
					if (op == "renew" || op == "revoke") != (token == "lease-token") {
						t.Errorf("wrong token on %s", op)
					}
					switch op {
					case "acquire", "resolve":
						r := provider.Result{Value: []byte("only-secret"), ExpiresAt: time.Now().Add(10 * time.Second)}
						if op == "acquire" {
							r.Lease = "lease-token"
						}
						return r, nil
					case "renew":
						if tc.outcome == "stalled renewal" {
							<-ctx.Done()
						}
						if tc.outcome == "extended then failed" && len(calls) == 2 {
							return provider.Result{ExpiresAt: time.Now().Add(20 * time.Second)}, nil
						}
						return provider.Result{}, errors.New("PRIVATE renewal details")
					case "revoke":
						return provider.Result{}, nil
					default:
						panic(op)
					}
				}
				s.providers["backup"] = g
				start := time.Now()
				a, err := s.Acquire(t.Context(), []binding.Request{
					{Env: "A", Name: "db", Type: "database/v1"}, {Env: "B", Name: "password"},
				})
				if err != nil {
					t.Fatal(err)
				}
				<-a.Context().Done()
				if time.Since(start) != tc.wantTTL || strings.Contains(context.Cause(a.Context()).Error(), "PRIVATE") {
					t.Fatalf("unsafe or unexpected cancellation after %s: %v", time.Since(start), context.Cause(a.Context()))
				}
				if err := a.Close(); err != nil {
					t.Fatal(err)
				}
				if err := a.Close(); err != nil || !slices.Equal(calls, tc.wantCalls) {
					t.Fatalf("calls: %v, %v", calls, err)
				}
			})
		})
	}
}

func TestAcquireDeadlineWithLease(t *testing.T) {
	s := load(t, providerConfig, bundle(t, "unused"))
	g := s.providers["backup"]
	var revoked bool
	g.call = func(ctx context.Context, op string, _ provider.Selector, lease string) (provider.Result, error) {
		if op == "acquire" {
			return provider.Result{Lease: "late"}, context.DeadlineExceeded
		}
		revoked = op == "revoke" && lease == "late" && ctx.Err() == nil
		return provider.Result{}, nil
	}
	s.providers["backup"] = g
	if err := s.Test(t.Context(), "password"); !errors.Is(err, context.DeadlineExceeded) || !revoked {
		t.Fatalf("late acquisition: %v, revoked: %v", err, revoked)
	}
}

func TestReverseCleanupOnPartialFailureAndCancellation(t *testing.T) {
	const config = `{"providers":{"p":{"extension":"demo"}},"secrets":{
		"first":{"provider":"p","ref":"a","mode":"acquire"},
		"second":{"provider":"p","ref":"b","mode":"acquire"},
		"last":{"provider":"p","ref":"c"}}}`
	for _, partial := range []bool{true, false} {
		s := load(t, config, bundle(t, "unused"))
		synctest.Test(t, func(t *testing.T) {
			var calls []string
			g := s.providers["p"]
			g.call = func(ctx context.Context, op string, sel provider.Selector, lease string) (provider.Result, error) {
				calls = append(calls, op+" "+sel.Ref)
				switch op {
				case "acquire":
					return provider.Result{Value: []byte("data"), Lease: "lease-" + sel.Ref, ExpiresAt: time.Now().Add(time.Hour)}, nil
				case "resolve":
					return provider.Result{}, context.DeadlineExceeded
				case "revoke":
					if ctx.Err() != nil || lease != "lease-"+sel.Ref {
						t.Errorf("canceled or incorrect revoke: %s", sel.Ref)
					}
					if sel.Ref == "b" {
						<-ctx.Done() // must be bounded and still allow revoking a
						return provider.Result{}, errors.New("PRIVATE revoke details")
					}
					return provider.Result{}, nil
				default:
					panic(op)
				}
			}
			s.providers["p"] = g
			req := []binding.Request{{Env: "A", Name: "first"}, {Env: "B", Name: "second"}}
			want := []string{"acquire a", "acquire b"}
			if partial {
				req = append(req, binding.Request{Env: "C", Name: "last"})
				want = append(want, "resolve c")
			}
			ctx, cancel := context.WithCancel(t.Context())
			start := time.Now()
			a, err := s.Acquire(ctx, req)
			cancel()
			if partial {
				if a != nil || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("partial acquire: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				err = a.Close()
			}
			if err == nil || strings.Contains(err.Error(), "PRIVATE") || time.Since(start) > 5*time.Second {
				t.Fatalf("unsafe or unbounded cleanup: %v", err)
			}
			if !slices.Equal(calls, append(want, "revoke b", "revoke a")) {
				t.Fatalf("cleanup sequence: %v", calls)
			}
		})
	}
}
