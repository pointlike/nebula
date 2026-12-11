// Package oci resolves image references with the operator's configured CLI.
// Only the resulting repository digest and platform travel with the work.
package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"nebula/internal/environment"
)

// Resolve prefers a locally installed tag. On a miss, read the registry
// manifest, leaving layer downloads to the selected worker. An explicit
// digest needs no CLI at all on a remote-only coordinator.
func Resolve(ctx context.Context, runtime, image, arch string) (string, error) {
	repo := environment.Repository(image)
	if _, digest, ok := strings.Cut(image, "@"); ok {
		return repo + "@" + digest, nil
	}
	tag := ":latest"
	if i := strings.LastIndexByte(image, ':'); i > strings.LastIndexByte(image, '/') {
		tag = image[i:]
	}
	ref := repo + tag
	local, err := inspect(ctx, runtime, ref)
	if err != nil && !inspectMiss(err) {
		return "", fmt.Errorf("inspect %q with %s: %w", image, runtime, err)
	}
	if err == nil && local.OS == "linux" && local.Architecture == arch {
		// A single image can have aliases on unrelated registries. Never
		// pick an arbitrary repository, nor silently substitute a remote
		// toolchain for a locally built image without a published digest.
		var match string
		for _, candidate := range local.RepoDigests {
			_, digest, ok := strings.Cut(candidate, "@")
			if ok && environment.Repository(candidate) == repo {
				if match != "" && match != digest {
					return "", fmt.Errorf("multiple digests for %q; specify an explicit repository digest", image)
				}
				match = digest
			}
		}
		if match == "" {
			return "", fmt.Errorf("local image %q has no repository digest; publish it or specify an explicit digest", image)
		}
		return repo + "@" + match, nil
	}
	args := []string{"manifest", "inspect"}
	if runtime == "docker" {
		// Docker's verbose form includes the digest for single manifests.
		args = append(args, "--verbose")
	}
	raw, err := output(ctx, runtime, append(args, ref)...)
	if err != nil {
		return "", fmt.Errorf("resolve %q with %s: %w; check registry access or specify a digest", image, runtime, err)
	}
	digest, err := manifestDigest(raw, arch)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", image, err)
	}
	return repo + "@" + digest, nil
}

type descriptor struct {
	Digest   string
	Platform struct{ OS, Architecture string }
}

func manifestDigest(raw []byte, arch string) (string, error) {
	// Podman returns an OCI index; Docker wraps descriptors per platform.
	var index struct {
		Descriptor descriptor
		Manifests  []descriptor
	}
	if len(raw) != 0 && raw[0] == '[' {
		var entries []struct{ Descriptor descriptor }
		if err := json.Unmarshal(raw, &entries); err != nil {
			return "", err
		}
		for _, entry := range entries {
			index.Manifests = append(index.Manifests, entry.Descriptor)
		}
	} else if err := json.Unmarshal(raw, &index); err != nil {
		return "", err
	} else if d := index.Descriptor; d.Digest != "" {
		if d.Platform.OS == "" && d.Platform.Architecture == "" {
			// A single manifest may omit platform data. The runtime must
			// still honor --platform when materializing this exact digest.
			return d.Digest, nil
		}
		index.Manifests = append(index.Manifests, d)
	}
	for _, d := range index.Manifests {
		if d.Platform.OS == "linux" && d.Platform.Architecture == arch && d.Digest != "" {
			return d.Digest, nil
		}
	}
	return "", fmt.Errorf("no digest for linux/%s; pull the image locally or specify a repository digest", arch)
}

type metadata struct {
	OS, Architecture string
	RepoDigests      []string
}

func inspect(ctx context.Context, runtime, ref string) (metadata, error) {
	raw, err := output(ctx, runtime, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}} {{json .RepoDigests}}", ref)
	if err != nil {
		return metadata{}, err
	}
	var result metadata
	platform, digests, _ := bytes.Cut(raw, []byte(" "))
	result.OS, result.Architecture, _ = strings.Cut(string(platform), "/")
	if result.OS == "" || result.Architecture == "" || json.Unmarshal(digests, &result.RepoDigests) != nil {
		return metadata{}, errors.New("invalid image metadata")
	}
	return result, nil
}

// Only a failed CLI lookup can mean that the image isn't installed.
// Bad metadata, cancellation and missing executables are not cache misses.
func inspectMiss(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit)
}

// Check prepares the actual pinned image without starting a container.
func Check(ctx context.Context, runtime string, pin environment.Pin) error {
	m, err := inspect(ctx, runtime, pin.Image)
	if err != nil && !inspectMiss(err) {
		return err
	}
	if err != nil || m.OS != pin.OS || m.Architecture != pin.Arch {
		// A locally cached multi-platform index may only have layers for
		// another architecture. Ask for the exact target before rejecting it.
		if _, err := output(ctx, runtime, "pull", "--quiet", "--platform", pin.OS+"/"+pin.Arch, pin.Image); err != nil {
			return fmt.Errorf("pull %s: %w", pin.Image, err)
		}
		m, err = inspect(ctx, runtime, pin.Image)
		if err != nil {
			return err
		}
	}
	if m.OS != pin.OS || m.Architecture != pin.Arch {
		return fmt.Errorf("expected %s/%s; found %s/%s", pin.OS, pin.Arch, m.OS, m.Architecture)
	}
	return nil
}

// Limit output from registry metadata, and keep CLI diagnostics (which can
// contain credentials and daemon paths) out of persistent run errors.
type response struct {
	data bytes.Buffer
	err  error
}

func (r *response) Write(b []byte) (int, error) {
	if r.data.Len()+len(b) > 4<<20 {
		r.err = errors.New("image metadata exceeds 4 MiB")
		return 0, r.err
	}
	return r.data.Write(b)
}

func output(ctx context.Context, runtime string, args ...string) ([]byte, error) {
	var out response
	cmd := exec.CommandContext(ctx, runtime, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if out.err != nil {
		return nil, out.err
	}
	return bytes.TrimSpace(out.data.Bytes()), err
}
