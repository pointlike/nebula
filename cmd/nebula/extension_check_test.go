package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func conformanceBundle(t *testing.T) (dir, marker string) {
	t.Helper()
	dir, marker = t.TempDir(), filepath.Join(t.TempDir(), "calls")
	manifest := fmt.Sprintf(`{"name":"acme","version":"1.0.0","protocol":1,
		"handlers":{"acme.deploy":{"command":["./deploy",%q]}}}`, marker)
	if err := os.WriteFile(filepath.Join(dir, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
echo called >> "$1"
echo stderr-secret >&2
request=$(cat)
case "$request" in
  *'"idempotencyKey":"'[a-f0-9]*) ;;
  *) exit 91 ;;
esac
case "$request" in
  *'"input":null'*) echo 'null' ;;
  *'"input":"exit-secret"'*) exit 7 ;;
  *'"input":"invalid"'*) echo 'invalid-result-secret' ;;
  *'"input":"delay"'*) exec sleep 10 ;;
  *'"input":"data"'*) echo '{"n":9007199254740993,"items":[1.0,true,null,-0.01,1e1000000]}' ;;
  *) echo '"result-secret"' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "deploy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, marker
}

func conformanceCases(t *testing.T, dir, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "tests.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestExtensionCheckIsStatic(t *testing.T) {
	dir, marker := conformanceBundle(t)
	var out strings.Builder
	check := func() extensionCheckReport {
		t.Helper()
		out.Reset()
		err := run(t.Context(), []string{"extension", "check", dir, "--json"}, &out, io.Discard)
		var report extensionCheckReport
		if err != nil || json.Unmarshal([]byte(out.String()), &report) != nil || report.Name != "acme" || report.Digest == "" || len(report.Tests) != 0 {
			t.Fatalf("check: %v, %s", err, out.String())
		}
		return report
	}
	if check().Fixtures != 0 {
		t.Fatal("unexpected tests")
	}
	if err := extensionCheck(t.Context(), []string{"test", dir}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "tests.json") {
		t.Fatalf("missing tests.json: %v", err)
	}
	const valid = `{"name":"first","handler":"acme.deploy","input":null,"output":null}`
	conformanceCases(t, dir, `[`+valid+`]`)
	if check().Fixtures != 1 {
		t.Fatal("missing fixture")
	}
	for _, bad := range []string{
		``, `null`, `[]`, `{}`, `[` + valid + `] {}`, `[` + valid + `,` + valid + `]`,
		`[` + strings.Replace(valid, "first", "\xff", 1) + `]`,
		`[{"name":"x","handler":"acme.deploy","output":null}]`,
		`[{"name":"x","handler":"acme.unknown","input":null,"output":null}]`,
		`[{"name":"x\nbad","handler":"acme.deploy","input":null,"output":null}]`,
		`[{"name":"x","handler":"acme.deploy","input":null}]`,
	} {
		conformanceCases(t, dir, bad)
		if err := extensionCheck(t.Context(), []string{"check", dir}, io.Discard, io.Discard); err == nil {
			t.Errorf("check accepted %s", bad)
		}
	}
	for _, expectation := range []string{
		`"exitCode":0`, `"exitCode":-1`, `"invalidResult":false`, `"timeout":null`,
		`"output":null,"timeout":true`, `"output":1,"output":2`, `"output":null,"exitCode":null`,
		`"output":1,"limit":"30s"`, `"output":1,"limit":"0s"`, `"output":1,"secret":true`,
		`"Output":1`, `"output":1,"timeout":"1s","limit":"500ms"`,
	} {
		conformanceCases(t, dir, `[`+valid+`,{"name":"bad","handler":"acme.deploy","input":"secret",`+expectation+`}]`)
		err := extensionCheck(t.Context(), []string{"test", dir}, io.Discard, io.Discard)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("test with %s: %v", expectation, err)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check or incomplete validation ran a command")
	}
	conformanceCases(t, dir, `[`+valid+`]`)
	if err := os.Remove(filepath.Join(dir, "deploy")); err != nil {
		t.Fatal(err)
	}
	if err := extensionCheck(t.Context(), []string{"check", dir}, io.Discard, io.Discard); err == nil {
		t.Fatal("check accepted missing executable")
	}
}

func TestExtensionConformance(t *testing.T) {
	dir, _ := conformanceBundle(t)
	conformanceCases(t, dir, `[
		{"name":"null","handler":"acme.deploy","input":null,"output":null},
		{"name":"json","handler":"acme.deploy","input":"data","output":{"items":[1e0,true,null,-10e-3,10E+999999],"n":9007199254740993},"limit":"500ms"},
		{"name":"exit","handler":"acme.deploy","input":"exit-secret","exitCode":7},
		{"name":"invalid","handler":"acme.deploy","input":"invalid","invalidResult":true},
		{"name":"slow","handler":"acme.deploy","input":"delay","timeout":true,"limit":"50ms"}
	]`)
	var out, logs strings.Builder
	err := run(t.Context(), []string{"extension", "test", "--json", dir}, &out, &logs)
	var report extensionCheckReport
	if err != nil || logs.Len() != 0 || json.Unmarshal([]byte(out.String()), &report) != nil || report.Fixtures != 5 || len(report.Tests) != 5 {
		t.Fatalf("test: %v, %s, logs %s", err, out.String(), logs.String())
	}
	for _, test := range report.Tests {
		if !test.Passed || test.Error != "" {
			t.Errorf("%+v", test)
		}
	}
}

func TestExtensionConformanceFailures(t *testing.T) {
	dir, _ := conformanceBundle(t)
	conformanceCases(t, dir, `[
		{"name":"mismatch","handler":"acme.deploy","input":"input-secret","output":"expected-secret"},
		{"name":"precision","handler":"acme.deploy","input":"data","output":{"items":[1,true,null,-0.01,1e1000000],"n":9007199254740992}},
		{"name":"wrong exit","handler":"acme.deploy","input":"exit-secret","exitCode":8},
		{"name":"unexpected invalid","handler":"acme.deploy","input":"invalid","timeout":true},
		{"name":"unexpected success","handler":"acme.deploy","input":null,"invalidResult":true},
		{"name":"last","handler":"acme.deploy","input":null,"output":null}
	]`)
	for _, args := range [][]string{{"test", dir}, {"test", dir, "--json"}} {
		var out, logs strings.Builder
		err := extensionCheck(t.Context(), args, &out, &logs)
		if err == nil || !strings.Contains(err.Error(), "5 of 6") || strings.Contains(out.String()+logs.String()+err.Error(), "secret") || out.Len() > 2048 {
			t.Fatalf("test: %v, %s, logs %s", err, out.String(), logs.String())
		}
		if len(args) == 3 {
			var report extensionCheckReport
			if json.Unmarshal([]byte(out.String()), &report) != nil || report.Failed != 5 || len(report.Tests) != 6 || !report.Tests[5].Passed {
				t.Fatal(out.String())
			}
		} else if !strings.Contains(out.String(), "FAIL wrong exit") || !strings.Contains(out.String(), "PASS last") {
			t.Fatal(out.String())
		}
	}
}

func TestExtensionConformanceSuiteDeadline(t *testing.T) {
	dir, _ := conformanceBundle(t)
	conformanceCases(t, dir, `[{"name":"slow","handler":"acme.deploy","input":"delay","timeout":true,"limit":"3s"}]`)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	var out strings.Builder
	err := extensionCheck(ctx, []string{"test", dir, "--json"}, &out, io.Discard)
	var report extensionCheckReport
	if !errors.Is(err, context.DeadlineExceeded) || json.Unmarshal([]byte(out.String()), &report) != nil || report.Failed != 1 {
		t.Fatalf("suite deadline counted as case timeout: %v, %s", err, out.String())
	}
}
