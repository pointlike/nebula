package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/provider"
	"nebula/internal/secrets"
)

type providerFixture struct {
	provider, operation, expect string
	secret                      provider.Selector
	config                      json.RawMessage
	limit                       time.Duration
}

// Validate the entire captured suite before invoking even the first provider.
// Only report the case index and fixed diagnostics, never the input.
func parseProviderFixtures(data []byte, providers []string) ([]providerFixture, error) {
	if data == nil {
		return nil, nil
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, errors.New("provider-tests.json: expected one UTF-8 JSON value")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if start, _ := d.Token(); start != json.Delim('[') || !d.More() {
		return nil, errors.New("provider-tests.json: expected a nonempty array")
	}
	var cases []providerFixture
	for d.More() {
		if len(cases) == 128 {
			return nil, errors.New("provider-tests.json: at most 128 cases allowed")
		}
		var tc providerFixture
		if err := tc.decode(d, providers); err != nil {
			return nil, fmt.Errorf("provider-tests.json case %d: %w", len(cases)+1, err)
		}
		cases = append(cases, tc)
	}
	return cases, nil
}

func (tc *providerFixture) decode(d *json.Decoder, providers []string) error {
	if start, _ := d.Token(); start != json.Delim('{') {
		return errors.New("expected an object")
	}
	var limit string
	fields := map[string]*string{
		"provider": &tc.provider, "operation": &tc.operation, "expect": &tc.expect,
		"ref": &tc.secret.Ref, "field": &tc.secret.Field, "limit": &limit,
	}
	for d.More() {
		key, _ := d.Token()
		if key == "config" && tc.config == nil {
			if d.Decode(&tc.config) != nil || tc.config[0] != '{' {
				return errors.New("config must be an object")
			}
			if !secrets.ValidConfig(tc.config) {
				return errors.New("invalid or duplicate config field")
			}
			continue
		}
		name := key.(string) // json.Valid checked object syntax above
		dst := fields[name]
		if dst == nil {
			return errors.New("unknown or duplicate field")
		}
		delete(fields, name)
		if d.Decode(dst) != nil || strings.TrimSpace(*dst) == "" || strings.ContainsAny(*dst, "\x00\ufffd") {
			return errors.New("expected a nonempty string")
		}
	}
	_, _ = d.Token()
	if !slices.Contains(providers, tc.provider) || tc.secret.Ref == "" {
		return errors.New("expected a declared provider and ref")
	}
	switch tc.operation {
	case "resolve", "check", "acquire":
	default:
		return errors.New("expected operation resolve, check or acquire")
	}
	if tc.expect != "ok" && tc.expect != "timeout" && tc.expect != "invalid_response" && !provider.ValidCode(tc.expect) {
		return errors.New("missing or unknown expectation")
	}
	tc.limit = 5 * time.Second
	if limit != "" {
		var err error
		tc.limit, err = time.ParseDuration(limit)
		if err != nil || tc.limit < time.Millisecond || tc.limit > 5*time.Second {
			return errors.New("expected a limit from 1ms to 5s")
		}
	}
	return nil
}
