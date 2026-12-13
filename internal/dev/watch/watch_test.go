package watch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
)

func write(t testing.TB, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func wait(t *testing.T, w *Watcher, want error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*interval)
	defer cancel()
	if err := w.Wait(ctx); !errors.Is(err, want) {
		t.Fatalf("Wait: got %v, want %v", err, want)
	}
}

func TestCompiledClosure(t *testing.T) {
	t.Chdir(t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		const pkg = "node_modules/@tools/math/"
		sources := map[string]string{
			"jobs/main.ts":                `import "@tools/math"`,
			pkg + "dist/a.js":             `import "units"`,
			"node_modules/units/index.ts": `export const unit = 1`,
		}
		for name, text := range sources {
			write(t, "app/"+name, text)
		}
		sources["node_modules/.exports/@tools/math"] = "./dist/a.js"
		manifest := "app/" + pkg + "package.json"
		write(t, manifest, `{}`)
		write(t, "app/node_modules/units/package.json", `{}`)
		write(t, "fixtures.json", "[]")
		w, err := New("app/jobs/main.ts", "app")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Track(sources, "fixtures.json"); err != nil {
			t.Fatal(err)
		}
		write(t, "app/"+pkg+"dist/unused.js", "unrelated")
		write(t, "app/node_modules/.exports/@tools/math", "not a file dependency")
		write(t, "app/out/generated.ts", "output")
		wait(t, w, context.DeadlineExceeded)
		write(t, manifest, `{"exports":{}}`)
		wait(t, w, nil)
		write(t, "app/node_modules/units/index.ts", "changed")
		wait(t, w, nil)
		write(t, "fixtures.json", "[{}]")
		wait(t, w, nil)

		// A new import replaces the old graph. Its source changed again
		// (same length) after the compiler read it but before Track.
		write(t, "app/jobs/main.ts", `import "../lib.ts"`)
		write(t, "app/lib.ts", "new")
		if err := w.Track(map[string]string{"jobs/main.ts": `import "../lib.ts"`, "lib.ts": "old"}); err != nil {
			t.Fatal(err)
		}
		wait(t, w, nil)
		write(t, manifest, `{}`)
		write(t, "app/node_modules/units/index.ts", "removed dependency")
		write(t, "fixtures.json", "[]")
		wait(t, w, context.DeadlineExceeded)
		write(t, "app/lib.ts", "latest")
		wait(t, w, nil)
	})
}

func TestAtomicSaveAndRecovery(t *testing.T) {
	dir := t.TempDir()
	entry, dep := filepath.Join(dir, "job.ts"), filepath.Join(dir, "dep.ts")
	write(t, entry, "job")
	write(t, dep, "one")
	w, err := New(entry, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Track(map[string]string{"dep.ts": "one"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dep)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dep+".tmp", "two")
	if err := os.Chtimes(dep+".tmp", before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dep+".tmp", dep); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		// Cancel during debounce. The next Wait still observes the save.
		ctx, cancel := context.WithTimeout(t.Context(), interval+interval/2)
		defer cancel()
		if err := w.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Wait: %v", err)
		}
		wait(t, w, nil)
		if err := os.Remove(dep); err != nil {
			t.Fatal(err)
		}
		wait(t, w, nil)
		if err := w.Track(nil); err != nil {
			t.Fatal(err)
		}
		wait(t, w, context.DeadlineExceeded)
		write(t, dep, "restored")
		// The missing file reappears while a retry is still compiling.
		if err := w.Track(nil); err != nil {
			t.Fatal(err)
		}
		wait(t, w, nil)
		write(t, entry, "job edited")
		wait(t, w, nil)
	})
}

func TestRejectAliases(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "job.ts")
	write(t, entry, "source")
	if _, err := New(entry, t.TempDir()); err == nil {
		t.Fatal("accepted out-of-root entry")
	}
	w, err := New(entry, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../job.ts", "a/../job.ts", "./job.ts", `..\job.ts`, entry} {
		if err := w.Track(map[string]string{name: ""}); err == nil {
			t.Errorf("accepted alias %q", name)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if err := w.Track(map[string]string{"link/outside.ts": ""}); err == nil {
		t.Fatal("accepted symlinked directory")
	}
}

func BenchmarkPollLargeClosure(b *testing.B) {
	dir := b.TempDir()
	sources := make(map[string]string)
	for i := range 1024 {
		name := fmt.Sprintf("lib/%d.ts", i)
		sources[name] = "export const x = 1"
		write(b, filepath.Join(dir, name), sources[name])
	}
	w, err := New(filepath.Join(dir, "lib/0.ts"), dir)
	if err != nil {
		b.Fatal(err)
	}
	if err := w.Track(sources); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if changed, err := w.scan(b.Context(), w.files, nil); changed || err != nil {
			b.Fatalf("idle poll: changed=%v err=%v", changed, err)
		}
	}
}
