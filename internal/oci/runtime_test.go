//go:build !windows

package oci

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/environment"
)

func TestResolveInstalledAndRegistryImages(t *testing.T) {
	dir := t.TempDir()
	const script = `#!/bin/sh
set -eu
case "$1" in
image)
  test "$5" = docker.io/library/gcc:15 || exit 2
  case "$LOCAL" in
    missing) exit 1 ;;
    huge) head -c 4194305 /dev/zero ;;
    *) echo "$LOCAL" ;;
  esac ;;
manifest)
  case "$0" in
    */docker) test "$*" = "manifest inspect --verbose docker.io/library/gcc:15" ;;
    */podman) test "$*" = "manifest inspect docker.io/library/gcc:15" ;;
  esac
  if [ -z "$REMOTE" ]; then echo "private registry diagnostics" >&2; exit 1; fi
  echo "$REMOTE" ;;
*) exit 99 ;;
esac
`
	for _, name := range []string{"docker", "podman"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	d := "sha256:" + strings.Repeat("a", 64)
	other := "sha256:" + strings.Repeat("b", 64)
	descriptor := `{"digest":"` + d + `","platform":{"os":"linux","architecture":"amd64"}}`
	remote := `{"Descriptor":` + descriptor + `}`
	for _, tc := range []struct{ runtime, local, registry, failure string }{
		{"docker", `linux/amd64 ["other/gcc@` + other + `","gcc@` + d + `"]`, "", ""},
		{"docker", `linux/amd64 ["gcc@` + d + `","docker.io/library/gcc@` + other + `"]`, remote, "multiple digests"},
		{"docker", `linux/amd64 ["elsewhere/gcc@` + other + `"]`, remote, "no repository digest"},
		{"docker", `linux/amd64 null`, remote, "no repository digest"},
		{"docker", `linux/arm64 ["gcc@` + other + `"]`, remote, ""},
		{"docker", "missing", "[" + remote + "]", ""},
		{"podman", "missing", `{"manifests":[` + descriptor + `]}`, ""},
		{"docker", "missing", "", "check registry access"},
		{"docker", "huge", remote, "exceeds 4 MiB"},
		{"docker", "malformed", remote, "invalid image metadata"},
	} {
		t.Setenv("LOCAL", tc.local)
		t.Setenv("REMOTE", tc.registry)
		got, err := Resolve(t.Context(), tc.runtime, "gcc:15", "amd64")
		if tc.failure != "" {
			if err == nil || !strings.Contains(err.Error(), tc.failure) || strings.Contains(err.Error(), "private") || got != "" {
				t.Errorf("%s: got %q, %v; want %q", tc.local, got, err, tc.failure)
			}
		} else if err != nil || got != "docker.io/library/gcc@"+d {
			t.Errorf("%s: got %q, %v", tc.local, got, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Resolve(ctx, "docker", "gcc:15", "amd64"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCheckVerifiesPlatformAfterPull(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cli := filepath.Join(dir, "docker")
	const script = `#!/bin/sh
set -eu
if [ "$1" = image ]; then
  if [ -f pulled ]; then echo "linux/$RESULT []"; else echo "linux/arm64 []"; fi
else
  test "$*" = "pull --quiet --platform linux/amd64 $REF"
  touch pulled
fi`
	if err := os.WriteFile(cli, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	p := environment.Pin{Image: "docker.io/library/gcc@sha256:" + strings.Repeat("c", 64), OS: "linux", Arch: "amd64"}
	t.Setenv("REF", p.Image)
	t.Setenv("RESULT", "arm64")
	if err := Check(t.Context(), cli, p); err == nil || !strings.Contains(err.Error(), "expected linux/amd64") {
		t.Fatalf("wrong platform: %v", err)
	}
	if err := os.Remove("pulled"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESULT", "amd64")
	if err := Check(t.Context(), cli, p); err != nil {
		t.Fatal(err)
	}
}
