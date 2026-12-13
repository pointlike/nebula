package extension

import (
	"fmt"
	"strings"
	"testing"
)

func TestRejectAmbiguousManifests(t *testing.T) {
	dir := bundleDir(t, example)
	replaced := func(old, new string) string { return strings.Replace(example, old, new, 1) }
	for test, data := range map[string]string{
		"trailing value":     example + `{}`,
		"duplicate name":     replaced(`"name":`, `"n\u0061me":"other","name":`),
		"duplicate handler":  replaced(`"acme.deploy":`, `"acme\u002edeploy":{"command":["x"]},"acme.deploy":`),
		"duplicate command":  replaced(`"command":`, `"command":["x"],"comm\u0061nd":`),
		"unknown top field":  replaced(`"protocol":`, `"extra":true,"protocol":`),
		"unknown nested":     replaced(`"command":`, `"env":{},"command":`),
		"case alias":         replaced(`"name":`, `"Name":`),
		"nested case alias":  replaced(`"command":`, `"Command":`),
		"missing version":    replaced(`"version":"1.2.0",`, ""),
		"null protocol":      replaced(`"protocol":1`, `"protocol":null`),
		"wrong protocol":     replaced(`"protocol":1`, `"protocol":2`),
		"reserved":           replaced("acme.deploy", "workspace.exec"),
		"no namespace":       replaced("acme.deploy", "exec"),
		"missing command":    replaced(`"command":["python3","deploy.py"]`, ""),
		"empty handlers":     `{"name":"a","version":"1","protocol":1,"handlers":{}}`,
		"invalid UTF-8":      replaced("deploy.py", "\xff"),
		"unpaired surrogate": replaced("deploy.py", `\ud800`),
	} {
		write(t, dir, "extension.json", data, 0600)
		if _, err := Load(dir); err == nil {
			t.Errorf("accepted %s", test)
		}
	}
	for _, invalid := range []string{
		`"python3 deploy.py"`, `null`, `[]`, `[""]`, `[" "]`, `["run",null]`, `["run",2]`,
		`["run","a\u0000b"]`, `["/bin/sh"]`, `["../run"]`, `["./../run"]`, `["./a/../run"]`,
		`["bin/run"]`, `["./"]`, `["./."]`, `["C:\\run"]`, `["./..\\run"]`,
		`["run"` + strings.Repeat(`,"a"`, maxArguments) + `]`,
		`["run","` + strings.Repeat("x", maxArgumentBytes+1) + `"]`,
	} {
		write(t, dir, "extension.json", replaced(`["python3","deploy.py"]`, invalid), 0600)
		if _, err := Load(dir); err == nil {
			t.Errorf("accepted command %.80s", invalid)
		}
	}
}

func TestValidateDescriptors(t *testing.T) {
	d := Descriptor{Name: "acme", Version: "1.2.0", Protocol: 1, Digest: strings.Repeat("ab", 32), Handlers: []string{"acme.deploy"}}
	for test, change := range map[string]func(*Descriptor){
		"name":              func(d *Descriptor) { d.Name = "../private" },
		"long name":         func(d *Descriptor) { d.Name = strings.Repeat("a", 65) },
		"version":           func(d *Descriptor) { d.Version = "v1\n" },
		"long version":      func(d *Descriptor) { d.Version = strings.Repeat("1", 65) },
		"protocol":          func(d *Descriptor) { d.Protocol = 0 },
		"uppercase digest":  func(d *Descriptor) { d.Digest = strings.ToUpper(d.Digest) },
		"short digest":      func(d *Descriptor) { d.Digest = d.Digest[1:] },
		"non-hex digest":    func(d *Descriptor) { d.Digest = strings.Repeat("g", 64) },
		"no handlers":       func(d *Descriptor) { d.Handlers = nil },
		"unsorted":          func(d *Descriptor) { d.Handlers = []string{"a.y", "a.x"} },
		"duplicate handler": func(d *Descriptor) { d.Handlers = []string{"a.x", "a.x"} },
	} {
		bad := d
		change(&bad)
		if err := ValidateDescriptors([]Descriptor{bad}); err == nil {
			t.Errorf("accepted %s", test)
		}
	}
	for _, name := range []string{"exec", "workspace.exec", "Nebula.a.b", ".a", "a.", "a..b", "é.b", "a. b", "a.-b", "a." + strings.Repeat("x", 127)} {
		bad := d
		bad.Handlers = []string{name}
		if err := ValidateDescriptors([]Descriptor{bad}); err == nil {
			t.Errorf("accepted handler %q", name)
		}
	}
	var full []Descriptor
	for i := range 64 {
		next := d
		next.Name = fmt.Sprintf("provider-%d", i)
		next.Handlers = []string{next.Name + ".a", next.Name + ".b"}
		full = append(full, next)
	}
	if err := ValidateDescriptors(full); err != nil {
		t.Fatal(err)
	}
	full[0].Handlers = full[0].Handlers[:1]
	if err := ValidateDescriptors(append(full, d)); err == nil {
		t.Error("accepted 65 bundles")
	}
	full[0].Handlers = []string{"a.x", "b.x", "c.x"}
	if err := ValidateDescriptors(full); err == nil {
		t.Error("accepted 129 handlers")
	}
}
