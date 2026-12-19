package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/resource"
)

type CacheOptions struct {
	Tools   []string `json:"tools,omitempty"`
	Version string   `json:"version,omitempty"`
}

type buildCache struct {
	project string
	locks   sync.Map // action key or tool path -> one-slot semaphore
	tools   sync.Map // executable path -> once-only fingerprint for this run
}

// A waiter has its own attempt budget. Don't make it wait for the other
// attempt to finish hashing a tool or publishing an identical build.
func (c *buildCache) lock(ctx context.Context, key string) (func(), error) {
	lock, ok := c.locks.Load(key)
	if !ok {
		lock, _ = c.locks.LoadOrStore(key, make(chan struct{}, 1))
	}
	sem := lock.(chan struct{})
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Handler scopes coordination to one run. Only explicitly cacheable commands
// take the lookup path; replay bypasses this handler entirely.
func (r Runner) Handler(project string, disabled bool) engine.Handler {
	cache := buildCache{project: project}
	return func(ctx context.Context, payload json.RawMessage) (engine.Result, error) {
		var spec Command
		if err := json.Unmarshal(payload, &spec); err != nil {
			return engine.Result{}, engine.InvalidInput(fmt.Errorf("decode exec: %w", err))
		}
		e, err := r.prepare(ctx, "exec", &spec)
		if err != nil {
			return engine.Result{}, engine.InvalidInput(err)
		}
		var result engine.Result
		var usage resource.Usage
		var ref *artifact.Ref
		if spec.Cache != nil && e.container == nil && !disabled && len(e.bindings) == 0 {
			result.Cache = &engine.CacheInfo{}
			ref, err = cache.build(ctx, e, spec, result.Cache, &usage)
		} else {
			if spec.Cache != nil {
				reason := "disabled"
				if e.container != nil && len(e.bindings) == 0 {
					reason = "container execution"
				}
				result.Cache = &engine.CacheInfo{Status: "bypass", Reason: reason}
			}
			ref, err = e.execute(ctx, spec, &usage)
		}
		if usage != (resource.Usage{}) {
			result.Usage = &usage
		}
		if err == nil {
			result.Output, err = json.Marshal(ref)
		}
		return result, err
	}
}

func (c *buildCache) build(ctx context.Context, r executor, spec Command, info *engine.CacheInfo, usage *resource.Usage) (*artifact.Ref, error) {
	key, err := c.key(ctx, spec)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		info.Status, info.Reason = "bypass", err.Error()
		return r.execute(ctx, spec, usage)
	}
	// The lock covers lookup through publication. A second consumer of the
	// same key sees the first result without opening another workspace.
	unlock, err := c.lock(ctx, key)
	if err != nil {
		return nil, err
	}
	defer unlock()
	file := filepath.Join(r.TempDir, "cache", key[:2], key+".json")
	info.Key = "sha256:" + key
	cached, reason := r.lookup(ctx, file, info.Key)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reason == "" {
		info.Status = "hit"
		if r.Logs != nil {
			fmt.Fprintf(engine.LogWriter(ctx, "cache", r.Logs), "cache hit: %s (%s)\n", spec.Argv[0], key[:12])
		}
		return &cached, nil
	}
	info.Status, info.Reason = "miss", reason
	ref, err := r.execute(ctx, spec, usage)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A disposable index must not turn a successful build into a failure.
	if err := publish(file, entry{Key: info.Key, Output: *ref}); err != nil {
		info.Reason = "index write failed: " + err.Error()
	}
	return ref, nil
}

type tool struct {
	Path   string
	Digest string
}

// The argv order is significant. Output paths and additional tool names are
// sets; encoding/json sorts environment keys. No run ID or scratch path enters
// the key. Bump the format when the runner's execution contract changes.
func (c *buildCache) key(ctx context.Context, spec Command) (string, error) {
	if _, overridden := spec.Env["PATH"]; overridden {
		return "", errors.New("custom PATH")
	}
	spec.Outputs = slices.Sorted(slices.Values(spec.Outputs))
	options := *spec.Cache
	options.Tools = slices.Compact(slices.Sorted(slices.Values(options.Tools)))
	spec.Cache = &options
	identity := struct {
		Format, Project, OS, Arch, Path string
		Command                         Command
		Tools                           []tool
	}{
		Format: "local-exec-v1", Project: c.project, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Path: os.Getenv("PATH"), Command: spec,
	}
	names := append([]string{spec.Argv[0]}, options.Tools...)
	for _, name := range names {
		if !filepath.IsAbs(name) && filepath.Base(name) != name {
			// A workspace-relative executable is covered by the input tree.
			if spec.Input != nil && filepath.IsLocal(name) {
				continue
			}
			return "", fmt.Errorf("untracked executable %q", name)
		}
		path, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("unresolved tool %q", name)
		}
		sum, err := c.fingerprint(ctx, path)
		if err != nil {
			return "", fmt.Errorf("fingerprint tool %q: %w", name, err)
		}
		identity.Tools = append(identity.Tools, tool{path, sum})
	}
	buf, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256(buf)
	return hex.EncodeToString(key[:]), nil
}

func (c *buildCache) fingerprint(ctx context.Context, path string) (string, error) {
	if sum, ok := c.tools.Load(path); ok {
		return sum.(string), nil
	}
	unlock, err := c.lock(ctx, "tool:"+path)
	if err != nil {
		return "", err
	}
	defer unlock()
	if sum, ok := c.tools.Load(path); ok {
		return sum.(string), nil
	}
	// An interrupted fingerprint must not poison later attempts.
	sum, err := hashTool(ctx, path)
	if err == nil {
		c.tools.Store(path, sum)
	}
	return sum, err
}

func hashTool(ctx context.Context, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	buf := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		hash.Write(buf[:n])
		if err == io.EOF {
			return hex.EncodeToString(hash.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

type entry struct {
	Key    string       `json:"key"`
	Output artifact.Ref `json:"output"`
}

func (r Runner) lookup(ctx context.Context, file, key string) (artifact.Ref, string) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return artifact.Ref{}, "not found"
	}
	var item entry
	if err != nil || json.Unmarshal(data, &item) != nil || item.Key != key {
		return artifact.Ref{}, "invalid index entry"
	}
	if err := r.Store.Verify(ctx, item.Output); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return artifact.Ref{}, "missing artifact"
		}
		return artifact.Ref{}, "invalid artifact"
	}
	return item.Output, ""
}

// Readers always see a complete old or new mapping, even across processes.
func publish(file string, item entry) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".entry-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := errors.Join(json.NewEncoder(tmp).Encode(item), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
