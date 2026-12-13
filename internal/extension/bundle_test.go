package extension

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const example = `{"name":"acme-deployment","version":"1.2.0","protocol":1,"handlers":{"acme.deploy":{"command":["python3","deploy.py"]}}}`

func write(t testing.TB, dir, name, data string, mode os.FileMode) {
	t.Helper()
	filename := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func bundleDir(t testing.TB, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "extension.json", manifest, 0600)
	return dir
}

func mustLoad(t testing.TB, dir string) *Bundle {
	t.Helper()
	b, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestImmutableSnapshot(t *testing.T) {
	const manifest = `{"name":"acme","version":"1.0.0-rc.2+build","protocol":1,"handlers":{
		"acme.test":{"command":["test-tool"]},
		"acme.deploy":{"command":["./bin/run","$HOME; echo hi",""]}}}`
	dir := bundleDir(t, manifest)
	write(t, dir, "bin/run", "original", 0700)
	write(t, dir, "tests.json", "[1]", 0600)
	write(t, dir, ".hidden", "a\x00b", 0600)
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	b := mustLoad(t, dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	d := b.Descriptor()
	d.Handlers[0] = "changed"
	b.Command("acme.deploy")[0] = "changed"
	fixtures, err := b.Fixtures()
	if err != nil || string(fixtures) != "[1]" {
		t.Fatalf("fixtures = %q, %v", fixtures, err)
	}
	fixtures[1] = '2'
	if got, err := b.Fixtures(); err != nil || string(got) != "[1]" {
		t.Fatalf("mutated fixtures = %q, %v", got, err)
	}
	if got := b.Descriptor().Handlers; !slices.Equal(got, []string{"acme.deploy", "acme.test"}) {
		t.Fatalf("handlers = %v", got)
	}
	if got := b.Command("acme.deploy"); !slices.Equal(got, []string{"./bin/run", "$HOME; echo hi", ""}) || b.Command("missing") != nil {
		t.Fatalf("argv = %q", got)
	}

	// Each work directory must be independent of both source and previous attempts.
	for range 2 {
		dest := t.TempDir()
		if err := b.Materialize(dest); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"extension.json": manifest, "bin/run": "original", ".hidden": "a\x00b", "tests.json": "[1]",
		} {
			if got, err := os.ReadFile(filepath.Join(dest, name)); err != nil || string(got) != want {
				t.Fatalf("%q = %q, %v", name, got, err)
			}
		}
		if info, err := os.Stat(filepath.Join(dest, "empty")); err != nil || !info.IsDir() {
			t.Fatalf("empty directory: %v, %v", info, err)
		}
		if got := mustLoad(t, dest).Descriptor().Digest; got != d.Digest {
			t.Fatalf("relocation changed digest: %s vs %s", got, d.Digest)
		}
		write(t, dest, "bin/run", "attempt output", 0600)
		if err := b.Materialize(dest); err == nil {
			t.Fatal("materialized into nonempty directory")
		}
	}
}

func TestDigestPinsWholeTree(t *testing.T) {
	dir := bundleDir(t, example)
	write(t, dir, ".hidden", "data", 0600)
	write(t, dir, "tests.json", "[]", 0600)
	b := mustLoad(t, dir)
	for _, tc := range []struct{ file, replacement string }{
		{"extension.json", example + "\n"}, {"tests.json", "[1]"}, {".hidden", "DATA"}, {"extra", ""},
	} {
		dest := t.TempDir()
		if err := b.Materialize(dest); err != nil {
			t.Fatal(err)
		}
		write(t, dest, tc.file, tc.replacement, 0600)
		if mustLoad(t, dest).Descriptor().Digest == b.Descriptor().Digest {
			t.Errorf("digest ignored change to %q", tc.file)
		}
	}
	if err := os.Rename(filepath.Join(dir, ".hidden"), filepath.Join(dir, ".renamed")); err != nil {
		t.Fatal(err)
	}
	if mustLoad(t, dir).Descriptor().Digest == b.Descriptor().Digest {
		t.Error("digest ignored renamed file")
	}
}

func TestFixturesAreOptionalAndBounded(t *testing.T) {
	dir := bundleDir(t, example)
	if data, err := mustLoad(t, dir).Fixtures(); err != nil || data != nil {
		t.Fatalf("absent fixtures = %v, %v", data, err)
	}
	write(t, dir, "tests.json", "", 0600)
	if data, err := mustLoad(t, dir).Fixtures(); err != nil || data == nil {
		t.Fatal("empty fixture file mistaken for absence")
	}
	write(t, dir, "tests.json", strings.Repeat("x", 1<<20), 0600)
	if data, err := mustLoad(t, dir).Fixtures(); err != nil || len(data) != 1<<20 {
		t.Fatalf("exact fixture limit: size %d, %v", len(data), err)
	}
	if err := os.Truncate(filepath.Join(dir, "tests.json"), 1<<20+1); err != nil {
		t.Fatal(err)
	}
	if _, err := mustLoad(t, dir).Fixtures(); err == nil {
		t.Fatal("accepted oversized fixtures")
	}
	dir = bundleDir(t, example)
	write(t, dir, "tests.json/child", "", 0600)
	if _, err := mustLoad(t, dir).Fixtures(); err == nil {
		t.Fatal("accepted a fixture directory")
	}
}

func TestLoadAll(t *testing.T) {
	first := bundleDir(t, example)
	differentName := strings.Replace(example, "acme-deployment", "zulu", 1)
	differentHandler := strings.Replace(example, "acme.deploy", "zulu.run", 1)
	last := bundleDir(t, strings.Replace(differentName, "acme.deploy", "zulu.run", 1))
	got, err := LoadAll([]string{last, first})
	if err != nil || len(got) != 2 || got[0].Descriptor().Name != "acme-deployment" || got[1].Descriptor().Name != "zulu" {
		t.Fatalf("ordered bundles = %v, %v", got, err)
	}
	for _, other := range []string{differentName, differentHandler} {
		if got, err := LoadAll([]string{first, bundleDir(t, other)}); err == nil || got != nil {
			t.Fatalf("accepted conflicting extension: %s", other)
		}
	}
}

func TestLoadLimits(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("accepted a missing manifest")
	}
	if _, err := Load(bundleDir(t, example+strings.Repeat(" ", maxManifestBytes))); err == nil {
		t.Error("accepted an oversized manifest")
	}
	dir := bundleDir(t, example)
	write(t, dir, "sub/file", "data", 0600)
	// Exercise the remaining aggregate budgets without allocating 64 MiB.
	if _, err := readSnapshot(dir, int64(len(example)+3), maxBundleEntries); err == nil {
		t.Error("did not account for cumulative bytes")
	}
	if _, err := readSnapshot(dir, maxBundleBytes, 2); err == nil {
		t.Error("did not count directories against the entry limit")
	}
	if err := os.Truncate(filepath.Join(dir, "sub/file"), maxBundleBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("accepted oversized sparse file")
	}
}

func BenchmarkLoad(b *testing.B) {
	dir := bundleDir(b, example)
	write(b, dir, "deploy.py", strings.Repeat("x", 1<<20), 0600)
	b.SetBytes(1 << 20)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Load(dir); err != nil {
			b.Fatal(err)
		}
	}
}
