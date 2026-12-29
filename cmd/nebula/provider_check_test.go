package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/extension"
	"nebula/internal/provider"
)

func providerTestBundle(t *testing.T) (dir, calls string) {
	t.Helper()
	dir, calls = t.TempDir(), filepath.Join(t.TempDir(), "private-calls")
	manifest := fmt.Sprintf(`{"name":"test","version":"1","protocol":1,
		"providers":{"vault":{"kind":"secrets","protocol":1,"command":["./private-provider",%q]}}}`, calls)
	if err := os.WriteFile(filepath.Join(dir, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
echo private-stderr >&2
request=$(cat)
case "$request" in
  *'"operation":"acquire"'*)
    echo acquire >> "$1"
    echo '{"value":"cHJpdmF0ZQ==","lease":"private-lease","expiresAt":"2090-01-01T00:00:00Z"}' ;;
  *'"operation":"renew"'*'"lease":"private-lease"'*)
    echo renew >> "$1"
    case "$request" in *'private-stall'*) exec sleep 10 ;; esac
    echo '{"expiresAt":"2091-01-01T00:00:00Z"}' ;;
  *'"operation":"revoke"'*'"lease":"private-lease"'*)
    echo revoke >> "$1"
    case "$request" in *'private-fail'*) exit 7 ;; esac
    echo '{"ok":true}' ;;
  *)
    echo resolve >> "$1"
    case "$request" in
      *'private-slow'*) exec sleep 10 ;;
      *'private-exit'*) exit 1 ;;
      *'private-config'*'private-ref'*'private-field'*) echo '{"error":{"code":"invalid"}}' ;;
      *) echo '{"value":"cHJpdmF0ZQ==","version":"private-version"}' ;;
    esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "private-provider"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, calls
}

func writeProviderSuite(t *testing.T, dir, suite string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "provider-tests.json"), []byte(suite), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestProviderCheckIsStatic(t *testing.T) {
	dir, calls := providerTestBundle(t)
	var out, logs strings.Builder
	check := func(n int) {
		t.Helper()
		out.Reset()
		err := run(t.Context(), []string{"provider", "check", dir, "--json"}, &out, &logs)
		var report providerCheckReport
		if err != nil || json.Unmarshal([]byte(out.String()), &report) != nil ||
			report.Name != "test" || len(report.Digest) != 64 || strings.Join(report.Providers, ",") != "vault" ||
			report.Fixtures != n || len(report.Tests) != 0 || strings.Contains(out.String(), "private") {
			t.Fatalf("check: %v, %s", err, out.String())
		}
	}
	reject := func(args ...string) {
		t.Helper()
		out.Reset()
		err := providerCheck(t.Context(), args, &out, &logs)
		if err == nil || logs.Len() != 0 || out.Len() != 0 || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), dir) {
			t.Fatalf("expected sanitized validation failure, got %v, %s, %s", err, out.String(), logs.String())
		}
	}
	check(0)
	reject("test", dir)
	reject("test", dir, "--token=private")
	reject("check", "--json=private", dir)
	reject("check", filepath.Join(dir, "private-absent"))
	const valid = `{"provider":"vault","operation":"resolve","ref":"private-ref","expect":"ok"}`
	writeProviderSuite(t, dir, "["+valid+"]")
	check(1)
	for _, invalid := range []string{
		"", `null`, `[]`, `[{}]`, `[` + valid + `] []`, `["` + "\xff" + `"]`,
		`[` + strings.Repeat(valid+",", 128) + valid + `]`,
		strings.Replace("["+valid+"]", `"vault"`, `"unknown"`, 1),
		strings.Replace("["+valid+"]", `"resolve"`, `"revoke"`, 1),
	} {
		writeProviderSuite(t, dir, invalid)
		reject("check", dir)
	}
	for _, bad := range []string{
		`"value":"private"`, `"env":["private"]`, `"lease":"private"`, `"Expect":"ok"`,
		`"expect":"ok","exp\u0065ct":"invalid"`, `"expect":"private"`, `"expect":null`,
		`"expect":"ok","field":null`, `"expect":"ok","config":null`, `"expect":"ok","config":[]`,
		`"expect":"ok","field":"\u0000"`, `"expect":"ok","config":{"a":"\ud800"}`,
		`"expect":"ok","config":{"nested":[{"k":true,"k":1}]}`, `"expect":"ok","config":{},"config":{}`,
		`"expect":"ok","limit":"0s"`, `"expect":"ok","limit":"6s"`, `"expect":"ok","limit":5`,
	} {
		writeProviderSuite(t, dir, `[`+valid+`,{"provider":"vault","operation":"resolve","ref":"private",`+bad+`}]`)
		reject("test", dir)
	}
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check or invalid test suite ran a command")
	}
	writeProviderSuite(t, dir, "["+valid+"]")
	if err := os.Remove(filepath.Join(dir, "private-provider")); err != nil {
		t.Fatal(err)
	}
	reject("check", dir)
	reject("check", "../../examples/extensions/junit")
}

func TestProviderCheckDemo(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("demo requires python3")
	}
	// The denied fixture would unexpectedly resolve if host grants leaked in.
	const dir = "../../examples/providers/demo"
	t.Setenv("DEMO_PROVIDER_TOKEN", "private-host-token")
	var out, logs strings.Builder
	err := run(t.Context(), []string{"provider", "test", "--json", dir}, &out, &logs)
	var report providerCheckReport
	if err != nil || logs.Len() != 0 || json.Unmarshal([]byte(out.String()), &report) != nil ||
		report.Fixtures != 9 || len(report.Tests) != report.Fixtures || report.Failed != 0 {
		t.Fatalf("demo: %v, %s, %s", err, out.String(), logs.String())
	}
	for i, test := range report.Tests {
		if test.Case != i+1 || !test.Passed || test.Error != "" {
			t.Errorf("case %d: %+v", i+1, test)
		}
	}
	b, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	client := provider.Client{Bundle: b, Name: "demo.token", Env: []string{"DEMO_PROVIDER_TOKEN"}}
	result, err := client.Call(t.Context(), "resolve", provider.Selector{Ref: "token"}, "")
	if err != nil || len(result.Value) == 0 || string(result.Value) == "private-host-token" {
		t.Fatalf("demo did not derive a credential from its explicit grant: %v", err)
	}
}

func TestProviderCheckFailuresAndCleanup(t *testing.T) {
	dir, calls := providerTestBundle(t)
	writeProviderSuite(t, dir, `[
		{"provider":"vault","operation":"resolve","ref":"private-ref","expect":"not_found"},
		{"provider":"vault","operation":"resolve","ref":"private-exit","expect":"unavailable"},
		{"provider":"vault","operation":"resolve","ref":"private-ref","field":"private-field","config":{"a":"private-config"},"expect":"invalid"},
		{"provider":"vault","operation":"acquire","ref":"private-stall","limit":"250ms","expect":"ok"},
		{"provider":"vault","operation":"acquire","ref":"private-fail","expect":"ok"},
		{"provider":"vault","operation":"acquire","ref":"private-ref","expect":"denied"},
		{"provider":"vault","operation":"acquire","ref":"private-ref","expect":"ok"}
	]`)
	for _, args := range [][]string{{"test", dir}, {"test", dir, "--json"}} {
		var out, logs strings.Builder
		err := providerCheck(t.Context(), args, &out, &logs)
		if err == nil || !strings.Contains(err.Error(), "5 of 7") || logs.Len() != 0 ||
			strings.Contains(out.String()+err.Error(), "private") || strings.Contains(out.String(), "cHJpdmF0ZQ==") ||
			strings.Contains(out.String(), dir) {
			t.Fatalf("test: %v, %s, %s", err, out.String(), logs.String())
		}
		if len(args) == 3 {
			var report providerCheckReport
			if json.Unmarshal([]byte(out.String()), &report) != nil || report.Failed != 5 ||
				len(report.Tests) != 7 || !report.Tests[2].Passed || !report.Tests[6].Passed {
				t.Fatal(out.String())
			}
		} else if !strings.Contains(out.String(), "FAIL case 1") || !strings.Contains(out.String(), "PASS case 7") {
			t.Fatal(out.String())
		}
		got, err := os.ReadFile(calls)
		if err != nil || strings.Join(strings.Fields(string(got)), " ") !=
			"resolve resolve resolve acquire renew revoke acquire renew revoke acquire revoke acquire renew revoke" {
			t.Fatalf("cleanup: %v, %s", err, got)
		}
		if err := os.Remove(calls); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProviderCheckSuiteDeadline(t *testing.T) {
	dir, _ := providerTestBundle(t)
	writeProviderSuite(t, dir, `[{"provider":"vault","operation":"resolve","ref":"private-slow","expect":"timeout"}]`)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	var out strings.Builder
	err := providerCheck(ctx, []string{"test", dir, "--json"}, &out, io.Discard)
	var report providerCheckReport
	if !errors.Is(err, context.DeadlineExceeded) || json.Unmarshal([]byte(out.String()), &report) != nil || report.Failed != 1 {
		t.Fatalf("suite deadline counted as case timeout: %v, %s", err, out.String())
	}
}

func TestProviderCheckLeaseTiming(t *testing.T) {
	for _, tt := range []struct {
		name              string
		ttl, wait, budget time.Duration
	}{
		// Acquisition finishes 150ms into the second. With whole-second
		// timestamps an immediate renewal would repeat the original expiry.
		{"whole seconds", 2 * time.Second, 925 * time.Millisecond, 200 * time.Millisecond},
		{"long lifetime", 24 * time.Hour, time.Second, 200 * time.Millisecond},
		{"short lifetime", 350 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tc := providerFixture{operation: "acquire", expect: "ok", limit: 200 * time.Millisecond}
				start := time.Now()
				var calls []string
				got := tc.run(t.Context(), func(ctx context.Context, op string, _ provider.Selector, token string) (provider.Result, error) {
					calls = append(calls, op)
					deadline, ok := ctx.Deadline()
					if !ok || ctx.Err() != nil || op != "acquire" && token != "fixture" {
						t.Fatalf("invalid call: %s", op)
					}
					switch op {
					case "acquire":
						if time.Until(deadline) != tc.limit {
							t.Fatal("wrong acquisition budget")
						}
						time.Sleep(150 * time.Millisecond)
						return provider.Result{Lease: "fixture", ExpiresAt: start.Add(tt.ttl)}, nil
					case "renew":
						if time.Since(start) != 150*time.Millisecond+tt.wait || time.Until(deadline) != tt.budget {
							t.Fatalf("renewed at %s with budget %s", time.Since(start), time.Until(deadline))
						}
						next := time.Now().Truncate(time.Second).Add(tt.ttl)
						if tt.ttl < time.Second {
							next = time.Now().Add(tt.ttl)
						}
						return provider.Result{ExpiresAt: next}, nil
					case "revoke":
						if time.Until(deadline) != 5*time.Second {
							t.Fatal("wrong cleanup budget")
						}
						return provider.Result{}, nil
					default:
						panic(op)
					}
				})
				if got != "" || strings.Join(calls, " ") != "acquire renew revoke" {
					t.Fatalf("case: %q, calls: %v", got, calls)
				}
			})
		})
	}
}

func TestProviderCheckLeaseFailureCleanup(t *testing.T) {
	for _, scenario := range []string{"unchanged", "expired", "canceled", "revoke timeout"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				tc := providerFixture{operation: "acquire", expect: "ok", limit: 5 * time.Second}
				expiry := time.Now().Add(time.Second)
				want, wantCalls := "expected ok, got renewal failure", "acquire renew revoke"
				if scenario == "canceled" {
					time.AfterFunc(100*time.Millisecond, cancel)
					wantCalls = "acquire revoke"
				}
				if scenario == "revoke timeout" {
					want = "revoke failed"
				}
				var calls []string
				got := tc.run(ctx, func(ctx context.Context, op string, _ provider.Selector, token string) (provider.Result, error) {
					calls = append(calls, op)
					switch op {
					case "acquire":
						return provider.Result{Lease: "fixture", ExpiresAt: expiry}, nil
					case "renew":
						if scenario == "unchanged" {
							return provider.Result{ExpiresAt: expiry}, nil
						}
						if scenario == "expired" {
							<-ctx.Done() // Even a late success cannot extend an expired lease.
						}
						return provider.Result{ExpiresAt: expiry.Add(time.Minute)}, nil
					case "revoke":
						deadline, ok := ctx.Deadline()
						if !ok || time.Until(deadline) != 5*time.Second || ctx.Err() != nil || token != "fixture" {
							t.Fatal("cleanup lacked an independent deadline or lease")
						}
						if scenario == "revoke timeout" {
							<-ctx.Done()
							return provider.Result{}, ctx.Err()
						}
						return provider.Result{}, nil
					default:
						panic(op)
					}
				})
				if got != want || strings.Join(calls, " ") != wantCalls {
					t.Fatalf("case: %q, calls: %v", got, calls)
				}
			})
		})
	}
}
