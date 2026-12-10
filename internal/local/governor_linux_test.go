//go:build linux

package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShrinkBeforeAdmittingElasticNeighbour(t *testing.T) {
	// Model the writable quota files of a delegated hierarchy. No privileged
	// cgroup setup is required to exercise the allocation policy in CI.
	a, b := &quota{path: t.TempDir(), min: 4000, preferred: 16000}, &quota{path: t.TempDir(), min: 8000, preferred: 8000}
	g := Governor{cpu: 16000, groups: []*quota{a}}
	expect := func(q *quota, want string) {
		t.Helper()
		contents, err := os.ReadFile(filepath.Join(q.path, "cpu.max"))
		if err != nil || string(contents) != want {
			t.Fatalf("cpu.max = %q, want %q (%v)", contents, want, err)
		}
	}
	if err := g.balance(); err != nil {
		t.Fatal(err)
	}
	expect(a, "1600000 100000")
	g.groups = append(g.groups, b)
	if err := g.balance(); err != nil {
		t.Fatal(err)
	}
	expect(a, "800000 100000")
	expect(b, "800000 100000")
	g.groups = g.groups[:1]
	if err := g.balance(); err != nil {
		t.Fatal(err)
	}
	expect(a, "1600000 100000")
}
