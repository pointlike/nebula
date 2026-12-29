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
  *'"input":"file"'*)
    test -z "$HOST_FIXTURE_TOKEN" && test "$(cat "$FIXTURE_FILE")" = fixture-secret || exit 92
    echo "$FIXTURE_FILE" >> "$1"
    cat "$FIXTURE_FILE" >&2
    echo true ;;
  *'"input":"echo"'*) printf '"%s"\n' "$(cat "$FIXTURE_FILE")" ;;
  *'"input":"unbound"'*) test -z "$FIXTURE_FILE" || exit 93; echo true ;;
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
	if len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "case 2 output") {
		t.Fatalf("expected a single advisory for the exact result: %v", report.Warnings)
	}
	for _, test := range report.Tests {
		if !test.Passed || test.Error != "" {
			t.Errorf("%+v", test)
		}
	}
}

func TestExtensionSDKPrecision(t *testing.T) {
	for _, n := range []string{`-9007199254740991`, `9.007199254740991E+15`, `0.1`, `1.0`, `-0`, `"9007199254740993"`} {
		if losesSDKPrecision(json.RawMessage(n)) {
			t.Errorf("unexpected warning for %s", n)
		}
	}
	for _, n := range []string{`9007199254740992`, `-9.007199254740993e15`, `0.100000000000000001`, `1e1000000`, `1e-1000000`} {
		if !losesSDKPrecision(json.RawMessage(n)) {
			t.Errorf("missing warning for %s", n)
		}
	}
	dir, _ := conformanceBundle(t)
	conformanceCases(t, dir, `[{"name":"nested","handler":"acme.deploy",
		"input":{"secret-key":[9007199254740993,1e900]},"output":[{"x":0.100000000000000001}]}]`)
	for _, args := range [][]string{{"check", dir}, {"check", dir, "--json"}} {
		var out, logs strings.Builder
		err := extensionCheck(t.Context(), args, &out, &logs)
		text := out.String()
		if err != nil || logs.Len() != 0 || !strings.Contains(text, "case 1 input") || !strings.Contains(text, "case 1 output") ||
			strings.Count(text, "SDK") != 2 || !strings.Contains(text, "strings") || strings.Contains(text, "secret") || strings.Contains(text, "9007199254740993") {
			t.Fatalf("check: %v, %s, logs %s", err, text, logs.String())
		}
	}
}

func TestExtensionFixtureValidation(t *testing.T) {
	dir, marker := conformanceBundle(t)
	const plain = `{"name":"first","handler":"acme.deploy","input":null,"output":null}`
	const bound = `{"name":"second","handler":"acme.deploy","input":null,"output":null,"bindings":{"TOKEN":"fixture-secret"}}`
	reject := func(data string) {
		t.Helper()
		conformanceCases(t, dir, data)
		var out strings.Builder
		err := extensionCheck(t.Context(), []string{"test", dir}, &out, &out)
		if err == nil || strings.Contains(err.Error(), "fixture-secret") || out.Len() != 0 {
			t.Fatalf("expected sanitized validation failure: %v, %s", err, out.String())
		}
	}
	for _, suite := range []string{
		`[` + bound + `]`, `{"version":1,"cases":[` + bound + `]}`, `{"version":3,"cases":[` + plain + `]}`,
		`{"cases":[` + bound + `]}`, `{"version":2,"cases":[]}`, `{"version":2,"cases":[` + plain + `]} {}`,
		`{"version":2,"versi\u006fn":2,"cases":[` + plain + `]}`, `{"version":2,"cases":[` + plain + `],"extra":1}`,
	} {
		reject(suite)
	}
	var aliases []string
	for i := range 16 {
		aliases = append(aliases, fmt.Sprintf(`"key%d":"fixture-secret"`, i))
	}
	for _, bad := range []string{
		`null`, `{}`, `{"TOKEN":""}`, `{"TOKEN":null}`, `{"PATH":"fixture-secret"}`, `{"bad-env":"fixture-secret"}`,
		`{"TOKEN":"one","T\u004fKEN":"two"}`, `{"TOKEN":{"env":"HOST_FIXTURE_TOKEN"}}`, `{"TOKEN":{"file":"/fixture-secret"}}`,
		`{"TOKEN":{"provider":"fixture-secret","ref":"token"}}`, `{"R":{"type":"bad"}}`, `{"R":{"type":"db/v1","extra":{}}}`,
		`{"R":{"type":"db/v1","config":null}}`, `{"R":{"type":"db/v1","config":{"a":[{"x":1,"x":2}]}}}`,
		`{"R":{"type":"db/v1","secrets":{"bad alias":"fixture-secret"}}}`, `{"R":{"type":"db/v1","secrets":{"a":"","a":"x"}}}`,
		`{"R":{"type":"db/v1","secrets":{"key":{"env":"HOST_FIXTURE_TOKEN"}}}}`,
		`{"R":{"type":"db/v1","secrets":{` + strings.Join(aliases, ",") + `}},"TOKEN":"fixture-secret"}`,
		`{"TOKEN":"` + strings.Repeat("x", 65537) + `"}`,
	} {
		second := strings.Replace(bound, `{"TOKEN":"fixture-secret"}`, bad, 1)
		reject(`{"version":2,"cases":[` + plain + `,` + second + `]}`)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid suite launched the first case")
	}
}

func TestExtensionFixtureFiles(t *testing.T) {
	dir, marker := conformanceBundle(t)
	t.Setenv("HOST_FIXTURE_TOKEN", "host-secret")
	t.Setenv("FIXTURE_FILE", "host-secret")
	conformanceCases(t, dir, `{"cases":[
		{"name":"read","handler":"acme.deploy","input":"file","output":true,"bindings":{"FIXTURE_FILE":"fixture-secret"}},
		{"name":"reject echo","handler":"acme.deploy","input":"echo","bindings":{"FIXTURE_FILE":"fixture-secret"},"invalidResult":true},
		{"name":"unbound","handler":"acme.deploy","input":"unbound","output":true}
	],"version":2}`)
	var out, logs strings.Builder
	if err := extensionCheck(t.Context(), []string{"check", dir}, &out, &logs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("static check launched a case")
	}
	err := extensionCheck(t.Context(), []string{"test", dir}, &out, &logs)
	if err != nil || strings.Contains(out.String(), "secret") || logs.Len() != 0 || strings.Count(out.String(), "PASS ") != 3 {
		t.Fatalf("test: %v, %s, logs %s", err, out.String(), logs.String())
	}
	data, err := os.ReadFile(marker)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if err != nil || len(lines) != 4 || !filepath.IsAbs(lines[1]) {
		t.Fatal("missing materialized file path")
	}
	if _, err := os.Stat(lines[1]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fixture file left behind")
	}
}

func TestExtensionFixtureSigner(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("signer requires python3")
	}
	const dir = "../../examples/providers/signer"
	var out, logs strings.Builder
	err := run(t.Context(), []string{"extension", "test", dir, "--json"}, &out, &logs)
	var report extensionCheckReport
	if err != nil || logs.Len() != 0 || strings.Contains(out.String(), "fixture-key") ||
		json.Unmarshal([]byte(out.String()), &report) != nil || report.Protocol != 1 || len(report.Tests) != 2 ||
		!report.Tests[0].Passed || !report.Tests[1].Passed {
		t.Fatalf("signer: %v, %s, logs %s", err, out.String(), logs.String())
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
