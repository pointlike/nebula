package secrets

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nebula/internal/binding"
	"nebula/internal/extension"
	"nebula/internal/provider"
)

const providerConfig = `{
 "providers":{"backup":{"extension":"demo","config":{"id":9007199254740993,"endpoint":"PRIVATE"},"env":["BOOTSTRAP"]}},
 "secrets":{"password":{"provider":"backup","ref":"PRIVATE/key","field":"pw","mode":"acquire"}},
 "resources":{"db":{"type":"database/v1","config":{"host":"PRIVATE"},"secrets":{"key":"password"}}}
}`

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func bundle(t *testing.T, commands ...string) *extension.Bundle {
	t.Helper()
	dir := t.TempDir()
	var entries []string
	for i, cmd := range commands {
		entries = append(entries, fmt.Sprintf(`"test%d":{"kind":"secrets","protocol":1,"command":[%q]}`, i, cmd))
	}
	write(t, filepath.Join(dir, "extension.json"), `{"name":"demo","version":"1","protocol":1,"providers":{`+strings.Join(entries, ",")+`}}`)
	b, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func load(t *testing.T, config string, bundles ...*extension.Bundle) *Store {
	t.Helper()
	file := filepath.Join(t.TempDir(), "bindings.json")
	write(t, file, config)
	s, err := Load(file, bundles)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInventoryAndPins(t *testing.T) {
	empty, err := Load("", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{nil, empty} {
		if len(s.Capabilities()) != 0 || len(s.Providers()) != 0 || s.ProviderFor("db") != "" || s.Test(t.Context(), "db") == nil {
			t.Fatal("expected empty inventory")
		}
	}
	b := bundle(t, "missing-test-provider")
	s := load(t, providerConfig, b)
	caps, infos := s.Capabilities(), s.Providers()
	if err := binding.ValidateCapabilities(caps); err != nil || len(caps) != 2 || caps[0].Name != "db" || caps[1].Name != "password" {
		t.Fatalf("capabilities: %v, %v", caps, err)
	}
	want := Info{"backup", "demo", "test0", "1", b.Descriptor().Digest}
	if !slices.Equal(infos, []Info{want}) || s.ProviderFor("password") != "backup" || s.ProviderFor("db") != "" || b.Check() == nil {
		t.Fatalf("provider summary or static check: %+v", infos)
	}
	public, _ := json.Marshal([]any{caps, infos})
	if strings.Contains(string(public), "PRIVATE") || strings.Contains(string(public), "BOOTSTRAP") {
		t.Fatal("inventory exposed settings")
	}
	caps[0].Name, infos[0].Name = "tamper", "tamper"
	if s.Capabilities()[0].Name != "db" || s.Providers()[0] != want {
		t.Fatal("inventory was mutable")
	}
	equivalent := strings.NewReplacer(
		`"extension":"demo"`, `"provider":"test0","extension":"demo","timeout":"5000ms"`,
		`"id":9007199254740993,"endpoint":"PRIVATE"`, `"endpoint":"PRIVATE", "id":9007199254740993`,
	).Replace(providerConfig)
	original := s.Capabilities()
	if !slices.Equal(original, load(t, equivalent, b).Capabilities()) {
		t.Fatal("formatting or explicit defaults changed pins")
	}
	for _, change := range [][2]string{
		{"9007199254740993", "9007199254740992"}, {"BOOTSTRAP", "API_TOKEN"},
		{"PRIVATE/key", "PRIVATE/other"}, {`"pw"`, `"pw2"`}, {"acquire", "resolve"}, {"password", "key2"},
	} {
		c := load(t, strings.ReplaceAll(providerConfig, change[0], change[1]), b).Capabilities()
		if c[0].Digest == original[0].Digest || c[1].Digest == original[1].Digest {
			t.Errorf("secret change did not propagate: %v", change)
		}
	}
	updated := load(t, providerConfig, bundle(t, "changed-provider")).Capabilities()
	if updated[0].Digest == original[0].Digest || updated[1].Digest == original[1].Digest {
		t.Fatal("provider bundle was not pinned")
	}
	resourceChange := load(t, strings.Replace(providerConfig, `"host":"PRIVATE"`, `"host":"other"`, 1), b).Capabilities()
	if original[0] == resourceChange[0] || original[1] != resourceChange[1] {
		t.Fatal("resource config should change just its own pin")
	}
}

func TestRejectInvalidConfig(t *testing.T) {
	b := bundle(t, "missing-test-provider")
	path := filepath.Join(t.TempDir(), "PRIVATE.json")
	for _, input := range []string{
		`null`, `{} {}`, `{"Secrets":{}}`, `{"providers":null}`, `{"secrets":{},"secre\u0074s":{}}`,
		`{"secrets":{"x":{"env":"PRIVATE","file":""}}}`, `{"secrets":{"x":{"env":"PRIVATE","mode":"resolve"}}}`,
		`{"secrets":{"x":{"file":"PRIVATE"}}}`, `{"secrets":{"x":{"file":"/PRIVATE","ref":"a"}}}`,
		`{"secrets":{"x":{"provider":"PRIVATE","ref":"a"}}}`, `{"secrets":{"bad/name":{"env":"PRIVATE"}}}`,
		`{"secrets":{"x":{"env":"PRIVATE"}},"resources":{"x":{"type":"db/v1"}}}`,
		`{"resources":{"x":{"type":"db/v1","config":{"a":[{"k":1,"k":2}]}}}}`,
		`{"resources":{"x":{"type":"db/v1","secrets":{"key":"PRIVATE"}}}}`,
		`{"resources":{"x":{"type":"db"}}}`, `{"resources":{"x":{"type":"db/v1","config":null}}}`,
		strings.Replace(providerConfig, `"acquire"`, `"PRIVATE"`, 1),
		strings.Replace(providerConfig, `"field":"pw"`, `"field":null`, 1),
		strings.Replace(providerConfig, `"BOOTSTRAP"`, `"PATH"`, 1),
		strings.Replace(providerConfig, `"BOOTSTRAP"`, `"X","X"`, 1),
		strings.Replace(providerConfig, `"extension"`, `"timeout":"0s","extension"`, 1),
		strings.Replace(providerConfig, `"extension"`, `"PRIVATE":1,"extension"`, 1),
		strings.Replace(providerConfig, `"extension"`, `"provider":"missing","extension"`, 1),
		`{}` + strings.Repeat(" ", 1<<20),
	} {
		write(t, path, input)
		if _, err := Load(path, []*extension.Bundle{b}); err == nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("invalid config accepted or disclosed: %.80s, %v", input, err)
		}
	}
	multi := bundle(t, "first", "second")
	write(t, path, providerConfig)
	if _, err := Load(path, []*extension.Bundle{multi}); err == nil {
		t.Fatal("ambiguous provider accepted")
	}
	s := load(t, strings.Replace(providerConfig, `"extension"`, `"provider":"test1","extension"`, 1), multi)
	if s.Providers()[0].Provider != "test1" {
		t.Fatal("explicit provider not honored")
	}
}

func TestRotationAndNestedMaterialization(t *testing.T) {
	dir := t.TempDir()
	file, config := filepath.Join(dir, "key"), filepath.Join(dir, "bindings.json")
	text := fmt.Sprintf(`{"secrets":{"a":{"env":"TEST_PASSWORD"},"b":{"file":%q}},
		"resources":{"db":{"type":"db/v1","config":{"id":9007199254740993},
		"secrets":{"nested":"b","shared":"a","alias":"b"}}}}`, file)
	write(t, config, text)
	s, err := Load(config, nil) // file does not exist here
	if err != nil || s.Test(t.Context(), "db") == nil {
		t.Fatalf("load should be static and Test should resolve: %v", err)
	}
	write(t, config, `{}`)
	t.Setenv("TEST_PASSWORD", "before")
	write(t, file, "binary\x00\n")
	req := []binding.Request{{Env: "A", Name: "a"}, {Env: "B", Name: "a"}, {Env: "DB", Name: "db", Type: "db/v1"}}
	first, err := s.Acquire(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	t.Setenv("TEST_PASSWORD", "after")
	write(t, file, "rotated")
	if !slices.Equal(s.Capabilities(), load(t, text).Capabilities()) {
		t.Fatal("rotation changed logical pins")
	}
	next, err := s.Acquire(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if v := next.Values(); len(v) != 2 || string(v[0]) != "after" || string(v[1]) != "rotated" {
		t.Fatalf("second attempt values: %q", v)
	}
	v := first.Values()
	if len(v) != 2 || string(v[0]) != "before" || string(v[1]) != "binary\x00\n" {
		t.Fatalf("first attempt values: %q", v)
	}
	v[0][0] = 'X'
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	const visible = "/run/credentials"
	env, err := first.Materialize(private, visible)
	if err != nil || len(env) != 3 || env["A"] != env["B"] {
		t.Fatalf("environment: %v, %v", env, err)
	}
	read := func(path string) string {
		t.Helper()
		if filepath.Dir(path) != visible {
			t.Fatalf("non-visible path %q", path)
		}
		f := filepath.Join(private, filepath.Base(path))
		if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0600 {
			t.Fatalf("permissions: %v, %v", st, err)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var db resource
	if err := json.Unmarshal([]byte(read(env["DB"])), &db); err != nil || db.Type != "db/v1" || string(db.Config) != `{"id":9007199254740993}` {
		t.Fatalf("resource: %+v, %v", db, err)
	}
	if db.Secrets["shared"] != env["A"] || read(env["A"]) != "before" ||
		db.Secrets["nested"] != db.Secrets["alias"] || read(db.Secrets["nested"]) != "binary\x00\n" {
		t.Fatal("wrong alias or secret contents")
	}
	if _, err := next.Materialize(private, visible); err == nil || read(env["A"]) != "before" {
		t.Fatal("overwrote a previous session")
	}
	write(t, file, strings.Repeat("x", provider.MaxValue+1))
	if err := s.Test(t.Context(), "db"); err == nil || strings.Contains(err.Error(), file) {
		t.Fatal("oversized file accepted or path disclosed")
	}
}

func TestBindingLimits(t *testing.T) {
	secrets, aliases := map[string]any{}, map[string]string{}
	for i := range binding.MaxCapabilities + 1 {
		name := fmt.Sprintf("s%d", i)
		secrets[name] = map[string]string{"env": "TEST_VALUE"}
		if i <= binding.MaxRequests {
			aliases[name] = name
		}
	}
	if _, err := parse(encode(map[string]any{"secrets": secrets}), nil); err == nil {
		t.Fatal("too many bindings accepted")
	}
	delete(secrets, "s255")
	delete(secrets, "s256")
	config := map[string]any{"secrets": secrets, "resources": map[string]any{
		"r": map[string]any{"type": "x/v1", "secrets": aliases},
	}}
	if _, err := parse(encode(config), nil); err == nil {
		t.Fatal("too many resource aliases accepted")
	}
	delete(aliases, "s16")
	s := load(t, string(encode(config)))
	t.Setenv("TEST_VALUE", "ok")
	req := []binding.Request{{Name: "r", Type: "x/v1", Env: "R"}, {Name: "s16", Env: "S"}}
	if _, err := s.Acquire(t.Context(), req); err == nil {
		t.Fatal("expanded acquisition over budget")
	}
	req[1].Name = "s0"
	a, err := s.Acquire(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
}
