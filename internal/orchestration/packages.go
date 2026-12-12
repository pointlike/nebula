package orchestration

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
)

// Bare imports have exactly one possible installation. Never search ancestor
// directories, follow aliases, or resolve a file by guessing an extension.
var packageName = regexp.MustCompile(`^(@[a-z0-9-][a-z0-9._-]*/)?[a-z0-9-][a-z0-9._-]*$`)

func splitPackage(spec string) (name, subpath string) {
	name, subpath, _ = strings.Cut(spec, "/")
	if strings.HasPrefix(name, "@") {
		base, rest, _ := strings.Cut(subpath, "/")
		name, subpath = name+"/"+base, rest
	}
	return name, subpath
}

func validPackagePath(name string) bool {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:*?#%\x00") {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.EqualFold(part, "node_modules") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}

// Reserve bare Node builtins even if a package with the same name is present.
// The name grammar also excludes the node: scheme and _-prefixed internals.
func nodeBuiltin(name string) bool {
	switch name {
	case "assert", "async_hooks", "buffer", "child_process", "cluster", "console", "constants",
		"crypto", "dgram", "diagnostics_channel", "dns", "domain", "events", "fs", "http", "http2",
		"https", "inspector", "module", "net", "os", "path", "perf_hooks", "process", "punycode",
		"querystring", "readline", "repl", "stream", "string_decoder", "sys", "timers", "tls",
		"trace_events", "tty", "url", "util", "v8", "vm", "wasi", "worker_threads", "zlib":
		return true
	}
	return false
}

func (m *moduleResolver) resolvePackage(spec string) (api.OnResolveResult, error) {
	name, subpath := splitPackage(spec)
	if !packageName.MatchString(name) || !validPackagePath(spec) || name == "@nebula/sdk" || nodeBuiltin(name) {
		return api.OnResolveResult{}, fmt.Errorf("import %q is unavailable in orchestration", spec)
	}

	// .exports cannot be a package name. One virtual key per export lets
	// CaptureEntry take just the mappings used by a pipeline, and keeps
	// them with the dependency sources on resume. Never save package.json.
	key := "node_modules/.exports/" + spec
	var target string
	if m.sources != nil {
		target = m.sources[key]
	} else {
		manifest := "node_modules/" + name + "/package.json"
		load, _ := m.manifests.LoadOrStore(name, sync.OnceValues(func() (packageObject, error) {
			return readExports(m.fsys, manifest, name)
		}))
		exports, err := load.(func() (packageObject, error))()
		if err != nil {
			return api.OnResolveResult{}, fmt.Errorf("import %q: %w", spec, err)
		}
		entry := "."
		if subpath != "" {
			entry += "/" + subpath
		}
		var conditions packageObject
		if json.Unmarshal(exports[entry], &conditions) != nil || json.Unmarshal(conditions["nebula"], &target) != nil {
			return api.OnResolveResult{}, fmt.Errorf("import %q requires an explicit nebula export in %s", spec, manifest)
		}
	}
	file, relative := strings.CutPrefix(target, "./")
	if !relative || !validPackagePath(file) || (path.Ext(file) != ".ts" && path.Ext(file) != ".js") {
		return api.OnResolveResult{}, fmt.Errorf("invalid or missing nebula export for %q: expected a package-relative .ts or .js file", spec)
	}
	m.imports.Store(key, target)
	return api.OnResolveResult{Namespace: "npm", Path: "node_modules/" + name + "/" + file}, nil
}

func packageRelative(importer, spec string) (api.OnResolveResult, error) {
	// Resolve *before* restoring the package prefix. An import that walks
	// out of its package must fail even if it would end up back inside it.
	name, file := splitPackage(strings.TrimPrefix(importer, "node_modules/"))
	target, err := modulePath(path.Dir(file), spec)
	if err != nil {
		return api.OnResolveResult{}, fmt.Errorf("package %q: %w", name, err)
	}
	canonical := path.Clean(spec)
	if !strings.HasPrefix(canonical, "../") {
		canonical = "./" + canonical
	}
	if spec != canonical || !validPackagePath(target) {
		return api.OnResolveResult{}, fmt.Errorf("invalid relative import %q in package %q", spec, name)
	}
	return api.OnResolveResult{Namespace: "npm", Path: "node_modules/" + name + "/" + target}, nil
}

// Match JSON keys exactly (unlike struct decoding) and reject ambiguous
// duplicates. Leave unrelated manifest fields and export branches opaque.
type packageObject map[string]json.RawMessage

func (o *packageObject) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return fmt.Errorf("expected a package object")
	}
	fields := make(packageObject)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		name := key.(string)
		if fields[name] != nil {
			return fmt.Errorf("duplicate package field")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return err
		}
		fields[name] = value
	}
	*o = fields
	return nil
}

func readExports(tree fs.FS, manifest, name string) (packageObject, error) {
	source, err := readModule(tree, manifest)
	if err != nil {
		return nil, err
	}
	var fields, exports packageObject
	if !utf8.ValidString(source) || json.Unmarshal([]byte(source), &fields) != nil {
		return nil, fmt.Errorf("invalid %s", manifest)
	}
	var declared string
	if raw := fields["name"]; raw != nil && (json.Unmarshal(raw, &declared) != nil || declared != name) {
		return nil, fmt.Errorf("package name mismatch in %s", manifest)
	}
	if json.Unmarshal(fields["exports"], &exports) != nil {
		return nil, fmt.Errorf("expected an exports object with a nebula condition in %s", manifest)
	}
	// A top-level condition object is shorthand for the root export only.
	// Mixing conditions with subpath keys is ambiguous.
	var conditions, subpaths bool
	for key := range exports {
		if strings.HasPrefix(key, ".") {
			subpaths = true
		} else {
			conditions = true
		}
	}
	if conditions && subpaths {
		return nil, fmt.Errorf("mixed conditions and subpaths in %s", manifest)
	}
	if conditions {
		return packageObject{".": fields["exports"]}, nil
	}
	return exports, nil
}

// The generated script alone can omit entire tree-shaken modules. Pin the
// exact package graph, including the selected export mappings, in stable order.
// Keep existing fingerprints for programs without any package imports.
func (m moduleLoader) pinPackages(p *Program) {
	var names []string
	m.imports.Range(func(key, _ any) bool {
		name := key.(string)
		if strings.HasPrefix(name, "node_modules/") {
			names = append(names, name)
		}
		return true
	})
	if len(names) == 0 {
		return
	}
	p.packages = true
	slices.Sort(names)
	h := sha256.New()
	h.Write(p.digest[:])
	for _, name := range names {
		source, _ := m.imports.Load(name)
		text := source.(string)
		fmt.Fprintf(h, "%d:%s%d:", len(name), name, len(text))
		io.WriteString(h, text)
	}
	copy(p.digest[:], h.Sum(nil))
}
