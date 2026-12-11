package environment

import (
	"strings"
	"testing"
)

func TestRepositoryAndPin(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("b", 64)
	for image, repo := range map[string]string{
		"gcc:15":                        "docker.io/library/gcc",
		"docker.io/gcc":                 "docker.io/library/gcc",
		"org/team/tool:V1.2":            "docker.io/org/team/tool",
		"localhost:5010/team/cc:1":      "localhost:5010/team/cc",
		"example.org:8080/a/b" + digest: "example.org:8080/a/b",
		"ci--test.org:5000/a_b/cc":      "ci--test.org:5000/a_b/cc",
	} {
		p := Pin{Version: 1, Executor: "container", Image: repo + digest, OS: "linux", Arch: "amd64", Network: "none"}
		s := Spec{Name: "builder", Network: "none", Image: image, Pin: &p}
		if err := s.CheckPin(); err != nil {
			t.Errorf("%s: %v", image, err)
		}
		p.Image = "unrelated.invalid/repo" + digest
		if s.Validate() == nil {
			t.Errorf("allowed registry substitution for %q", image)
		}
	}
	p := Pin{Version: 1, Executor: "container", Image: "docker.io/library/gcc" + digest, OS: "linux", Arch: "amd64", Network: "none"}
	s := Spec{Name: "builder", Network: "none", Image: "gcc" + digest, Pin: &p}
	if err := s.CheckPin(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Pin){
		func(p *Pin) { p.Version++ },
		func(p *Pin) { p.Image = "gcc:15" },
		func(p *Pin) { p.Image = "gcc" + digest },
		func(p *Pin) { p.Image = "docker.io/library/gcc@sha256:" + strings.Repeat("a", 64) },
		func(p *Pin) { p.Network = "bridge" },
		func(p *Pin) { p.Executor = "host" },
		func(p *Pin) { p.Arch = "" },
	} {
		other, pin := s, p
		other.Pin = &pin
		change(other.Pin)
		if s.Equal(other) || other.CheckPin() == nil {
			t.Errorf("allowed incompatible pin: %+v", other.Pin)
		}
	}
}

func TestImageIsAReference(t *testing.T) {
	for _, image := range []string{"", "-v:/", "docker://alpine", "gcc:1 --privileged", "gcc\n", "a//b", "reg/../x",
		"gcc@sha256:abcd", "a:b@registry.example/image", "x:tag@sha256:" + strings.Repeat("0", 64), "a:b:c", "bad_host.org/cc"} {
		if (Spec{Name: "e", Image: image, Network: "none"}).Validate() == nil {
			t.Errorf("accepted %q", image)
		}
	}
}
