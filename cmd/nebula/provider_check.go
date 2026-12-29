package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"nebula/internal/extension"
	"nebula/internal/provider"
)

type providerCheckReport struct {
	Name      string               `json:"name"`
	Version   string               `json:"version"`
	Protocol  int                  `json:"protocol"`
	Digest    string               `json:"digest"`
	Providers []string             `json:"providers"`
	Fixtures  int                  `json:"fixtures"`
	Tests     []providerTestResult `json:"tests,omitempty"`
	Failed    int                  `json:"failed,omitempty"`
}

type providerTestResult struct {
	Case      int    `json:"case"`
	Operation string `json:"operation"`
	Passed    bool   `json:"passed"`
	Error     string `json:"error,omitempty"`
}

func providerCheck(ctx context.Context, args []string, out, logs io.Writer) error {
	const usage = "usage: nebula provider check|test DIR [--json]"
	if len(args) == 0 || args[0] != "check" && args[0] != "test" {
		return errors.New(usage)
	}
	f := flag.NewFlagSet("provider "+args[0], flag.ContinueOnError)
	// Flag diagnostics can quote arguments, including accidental credentials.
	f.SetOutput(io.Discard)
	asJSON := f.Bool("json", false, "print a JSON report")
	pos, err := parseArgs(f, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(logs, usage)
		return err
	}
	if err != nil || len(pos) != 1 || pos[0] == "" {
		return errors.New(usage)
	}
	b, err := extension.Load(pos[0])
	if err != nil {
		return errors.New("invalid or unreadable provider bundle")
	}
	providers := b.Providers()
	if len(providers) == 0 {
		return errors.New("bundle declares no providers")
	}
	if b.Check() != nil {
		return errors.New("missing or non-executable bundle command")
	}
	data, err := b.ProviderFixtures()
	if err != nil {
		return err
	}
	fixtures, err := parseProviderFixtures(data, providers)
	if err != nil {
		return err
	}
	d := b.Descriptor()
	report := providerCheckReport{
		Name: d.Name, Version: d.Version, Protocol: d.Protocol, Digest: d.Digest,
		Providers: providers, Fixtures: len(fixtures),
	}
	if args[0] == "test" {
		if len(fixtures) == 0 {
			return errors.New("provider test requires provider-tests.json in the bundle")
		}
		err = report.run(ctx, b, fixtures)
	}
	if writeErr := report.write(out, *asJSON); writeErr != nil {
		return writeErr
	}
	return err
}

func (r providerCheckReport) write(out io.Writer, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(r)
	}
	var buf strings.Builder
	fmt.Fprintf(&buf, "%s@%s (protocol %d, %s)\nProviders: %s\nFixtures: %d\n",
		r.Name, r.Version, r.Protocol, r.Digest, strings.Join(r.Providers, ", "), r.Fixtures)
	for _, test := range r.Tests {
		if test.Passed {
			fmt.Fprintf(&buf, "PASS case %d (%s)\n", test.Case, test.Operation)
		} else {
			fmt.Fprintf(&buf, "FAIL case %d (%s): %s\n", test.Case, test.Operation, test.Error)
		}
	}
	_, err := io.WriteString(out, buf.String())
	return err
}

func (r *providerCheckReport) run(ctx context.Context, b *extension.Bundle, fixtures []providerFixture) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for i, tc := range fixtures {
		var problem string
		if ctx.Err() == nil {
			// Fixtures never grant access to host environment variables.
			client := provider.Client{Bundle: b, Name: tc.provider, Config: tc.config}
			problem = tc.run(ctx, client.Call)
		}
		// Interrupting the suite must never satisfy a case expecting a timeout.
		interrupted := ctx.Err()
		if interrupted != nil {
			problem = "suite interrupted"
		}
		r.Tests = append(r.Tests, providerTestResult{i + 1, tc.operation, problem == "", problem})
		if problem != "" {
			r.Failed++
		}
		if interrupted != nil {
			return interrupted
		}
	}
	if r.Failed != 0 {
		return fmt.Errorf("%d of %d provider tests failed", r.Failed, r.Fixtures)
	}
	return nil
}

type fixtureProviderCall func(context.Context, string, provider.Selector, string) (provider.Result, error)

func (tc providerFixture) run(ctx context.Context, call fixtureProviderCall) string {
	op, cancel := context.WithTimeout(ctx, tc.limit)
	result, err := call(op, tc.operation, tc.secret, "")
	cancel()
	got := provider.Outcome(err)
	if tc.operation == "acquire" && result.Lease != "" {
		if err == nil && tc.expect == "ok" && !tc.renew(ctx, call, result) {
			got = "renewal failure"
		}
		// Revoke even on unexpected success, failed renewal or cancellation.
		// Match the worker's independent five-second cleanup budget.
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if _, err := call(cleanup, "revoke", tc.secret, result.Lease); err != nil {
			return "revoke failed"
		}
	}
	if got != tc.expect {
		return "expected " + tc.expect + ", got " + got
	}
	return ""
}

func (tc providerFixture) renew(ctx context.Context, call fixtureProviderCall, lease provider.Result) bool {
	// Workers renew halfway through the remaining lifetime. Cap the fixture
	// wait at one clock tick of a provider using whole-second timestamps.
	select {
	case <-ctx.Done():
		return false
	case <-time.After(min(time.Until(lease.ExpiresAt)/2, time.Second)):
	}
	// Renewal has its own operation budget and must finish before expiry.
	deadline := time.Now().Add(tc.limit)
	if lease.ExpiresAt.Before(deadline) {
		deadline = lease.ExpiresAt
	}
	renew, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if renew.Err() != nil {
		return false
	}
	next, err := call(renew, "renew", tc.secret, lease.Lease)
	return err == nil && time.Now().Before(deadline) && next.ExpiresAt.After(lease.ExpiresAt)
}
