//go:build unix

package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/provider"
)

func TestStaticCheckAndExplicitProbe(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	b := bundle(t, "probe")
	config := strings.Replace(providerConfig, `"extension"`, `"provider":"test0","extension"`, 1)
	s := load(t, config, b)
	if b.Check() == nil {
		t.Fatal("missing executable accepted")
	}
	const script = `#!/bin/sh
set -eu
IFS= read -r request
if test "$BOOTSTRAP" = deny; then
    echo "$request" >&2
    echo '{"error":{"code":"denied"}}'
    exit
fi
case "$request" in
    *'"operation":"acquire"'*'"id":9007199254740993'*'"ref":"PRIVATE/key","field":"pw"'*)
        echo acquire >> "$BOOTSTRAP"
        echo '{"value":"cHJpdmF0ZQ==","lease":"opaque","expiresAt":"2099-01-02T03:04:05Z"}' ;;
    *'"operation":"revoke"'*'"lease":"opaque"'*)
        echo revoke >> "$BOOTSTRAP"
        echo '{"ok":true}' ;;
    *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "probe"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	t.Setenv("BOOTSTRAP", log)
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("static check ran the provider")
	}
	if err := s.Test(t.Context(), "db"); err != nil {
		t.Fatal(err)
	}
	if calls, err := os.ReadFile(log); err != nil || string(calls) != "acquire\nrevoke\n" {
		t.Fatalf("explicit probe: %q, %v", calls, err)
	}
	t.Setenv("BOOTSTRAP", "deny")
	if err := s.Test(t.Context(), "password"); err == nil || provider.Diagnostic(err) != "secret provider: denied" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("unsafe or lost diagnostic: %v", err)
	}
}
