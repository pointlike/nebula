package extension

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const providerManifest = `{"name":"hashicorp.vault","version":"1","protocol":1,
	"providers":{"vault":{"kind":"secrets","protocol":1,"command":["./vault"]}}}`

func TestProviderOnlyBundle(t *testing.T) {
	dir := bundleDir(t, providerManifest)
	write(t, dir, "vault", "original", 0700)
	b := mustLoad(t, dir)
	d := b.Descriptor()
	if d.Name != "hashicorp.vault" || !digest.MatchString(d.Digest) || len(d.Handlers) != 0 || b.Command("vault") != nil {
		t.Fatalf("provider-only descriptor: %+v", d)
	}
	if err := ValidateDescriptors([]Descriptor{d}); err == nil {
		t.Fatal("accepted a provider-only advertisement")
	}
	write(t, dir, "vault", "changed", 0700)
	if d.Digest == mustLoad(t, dir).Descriptor().Digest {
		t.Fatal("provider executable not pinned")
	}
	other := bundleDir(t, strings.Replace(example, "acme-deployment", d.Name, 1))
	if _, err := LoadAll([]string{dir, other}); err == nil {
		t.Fatal("accepted duplicate provider/handler bundle names")
	}
	// Provider names, unlike handler names, are scoped to a bundle.
	alias := bundleDir(t, strings.Replace(providerManifest, d.Name, "acme", 1))
	bundles, err := LoadAll([]string{dir, alias})
	if err != nil || len(bundles) != 2 || bundles[0].Descriptor().Name != "acme" {
		t.Fatalf("provider bundle order: %v, %v", bundles, err)
	}
}

func TestMixedBundleSeparatesCommands(t *testing.T) {
	const manifest = `{"name":"mixed","version":"1","protocol":1,
		"handlers":{"acme.deploy":{"command":["./handler"]}},
		"providers":{
			"vault":{"kind":"secrets","protocol":1,"command":["./private","$HOME; echo hi",""]},
			"backup":{"command":["./private"],"protocol":1,"kind":"secrets"}}}`
	dir := bundleDir(t, manifest)
	write(t, dir, "handler", "", 0700)
	if err := mustLoad(t, dir).Check(); err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("missing provider: %v", err)
	}
	write(t, dir, "private", "", 0700)
	b := mustLoad(t, dir)
	if err := os.Remove(filepath.Join(dir, "handler")); err != nil {
		t.Fatal(err)
	}
	if err := mustLoad(t, dir).Check(); err == nil || !strings.Contains(err.Error(), "handler") {
		t.Fatalf("missing handler: %v", err)
	}
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	b.Providers()[0] = "changed"
	b.Provider("vault")[0] = "changed"
	if !slices.Equal(b.Providers(), []string{"backup", "vault"}) || !slices.Equal(b.Provider("vault"), []string{"./private", "$HOME; echo hi", ""}) {
		t.Fatalf("providers = %v, argv = %q", b.Providers(), b.Provider("vault"))
	}
	if b.Command("vault") != nil || b.Provider("acme.deploy") != nil || !slices.Equal(b.Command("acme.deploy"), []string{"./handler"}) {
		t.Fatal("provider and handler registrations overlap")
	}
	d := b.Descriptor()
	data, err := json.Marshal(d)
	if err != nil || !slices.Equal(d.Handlers, []string{"acme.deploy"}) || strings.Contains(string(data), "vault") || strings.Contains(string(data), "private") {
		t.Fatalf("public descriptor: %s, %v", data, err)
	}
}

func TestRejectInvalidProviders(t *testing.T) {
	dir := bundleDir(t, providerManifest)
	for _, tc := range [][2]string{
		{`"hashicorp.vault"`, `"../private"`},
		{`"version":"1"`, `"version":""`},
		{`"protocol":1`, `"protocol":0`},
		{`"providers":`, `"providers":{},"providers":`},
		{`"vault":`, `"vault":{"kind":"secrets","protocol":1,"command":["x"]},"v\u0061ult":`},
		{`"vault":`, `"bad/name":`},
		{`"vault":`, `"":`},
		{`"kind":"secrets",`, ``},
		{`"secrets"`, `"secret"`},
		{`"kind":`, `"Kind":`},
		{`"kind":`, `"kind":"secrets","kind":`},
		{`"protocol":1,"command"`, `"command"`},
		{`"protocol":1,"command"`, `"protocol":2,"command"`},
		{`"command":`, `"env":{},"command":`},
		{`["./vault"]`, `[]`},
		{`["./vault"]`, `["./../vault"]`},
		{`["./vault"]`, `["vault",null]`},
	} {
		data := strings.Replace(providerManifest, tc[0], tc[1], 1)
		write(t, dir, manifestName, data, 0600)
		if _, err := Load(dir); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
	for _, data := range []string{
		`{"name":"a","version":"1","protocol":1,"providers":{},"handlers":{}}`,
		strings.Replace(example, `"command":`, `"kind":"secrets","command":`, 1),
	} {
		write(t, dir, manifestName, data, 0600)
		if _, err := Load(dir); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
}

func TestProviderFixtures(t *testing.T) {
	dir := bundleDir(t, providerManifest)
	write(t, dir, "tests.json", "handler", 0600)
	if data, err := mustLoad(t, dir).ProviderFixtures(); err != nil || data != nil {
		t.Fatalf("absent provider fixtures = %q, %v", data, err)
	}
	write(t, dir, "provider-tests.json", "provider", 0600)
	b := mustLoad(t, dir)
	data, err := b.ProviderFixtures()
	if err != nil || string(data) != "provider" {
		t.Fatalf("fixtures = %q, %v", data, err)
	}
	data[0] = 'x'
	if err := os.Truncate(filepath.Join(dir, "provider-tests.json"), 1<<20+1); err != nil {
		t.Fatal(err)
	}
	if data, err := b.ProviderFixtures(); err != nil || string(data) != "provider" {
		t.Fatal("mutated fixture snapshot")
	}
	if _, err := mustLoad(t, dir).ProviderFixtures(); err == nil {
		t.Fatal("accepted oversized provider fixtures")
	}
}
