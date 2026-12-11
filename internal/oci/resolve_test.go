package oci

import (
	"strings"
	"testing"
)

func TestIndexSelectsTargetPlatform(t *testing.T) {
	for _, index := range []string{
		`{"manifests":[{"digest":"arm","platform":{"os":"linux","architecture":"arm64"}},
			{"digest":"windows","platform":{"os":"windows","architecture":"amd64"}},
			{"digest":"desired","platform":{"os":"linux","architecture":"amd64"}}]}`,
		`[{"Descriptor":{"digest":"attestation","platform":{"os":"unknown","architecture":"unknown"}}},
			{"Descriptor":{"digest":"desired","platform":{"os":"linux","architecture":"amd64"}}}]`,
	} {
		if d, err := manifestDigest([]byte(index), "amd64"); err != nil || d != "desired" {
			t.Fatalf("got %q, %v", d, err)
		}
		if _, err := manifestDigest([]byte(index), "s390x"); err == nil {
			t.Fatal("allowed platform fallback")
		}
	}
}

func TestDigestResolutionNeedsNoRuntime(t *testing.T) {
	ref := "alpine@sha256:" + strings.Repeat("c", 64)
	got, err := Resolve(t.Context(), "not-installed", ref, "arm64")
	if err != nil || got != "docker.io/library/"+ref {
		t.Fatalf("%q, %v", got, err)
	}
}
