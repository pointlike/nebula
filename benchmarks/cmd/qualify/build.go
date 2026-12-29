//go:build unix

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"nebula/internal/release"
)

// Own the whole command group: canceling go test must also stop the
// coordinator and worker subprocesses started by the test binary.
func (r *run) command(dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(r.ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(r.env, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.Output()
	if err != nil {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		if r.ctx.Err() != nil {
			return nil, r.ctx.Err()
		}
		// Subprocess output may contain environment values or signed URLs.
		// Only structured test results are included in the public report.
		return out, fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return out, nil
}

func (r *run) build(c *check) error {
	cache, err := exec.CommandContext(r.ctx, "go", "env", "GOCACHE", "GOMODCACHE").Output()
	if err != nil {
		return err
	}
	dirs := strings.Split(strings.TrimSpace(string(cache)), "\n")
	if len(dirs) != 2 {
		return errors.New("expected Go build and module cache paths")
	}
	r.env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + r.dir, "TMPDIR=" + r.dir, "NEBULA_CONFIG_DIR=" + filepath.Join(r.dir, "config"),
		"GOCACHE=" + dirs[0], "GOMODCACHE=" + dirs[1], "GOWORK=off", "GOMAXPROCS=2", "CGO_ENABLED=0",
	}
	for _, k := range []string{"GOPROXY", "npm_config_cache", "npm_config_offline", "SSL_CERT_FILE"} {
		if v := os.Getenv(k); v != "" {
			r.env = append(r.env, k+"="+v)
		}
	}
	head, err := r.command("", nil, "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	r.report.Commit = strings.TrimSpace(string(head))
	status, err := r.command("", nil, "git", "status", "--porcelain")
	if err != nil {
		return err
	}
	r.report.Dirty = len(status) > 0

	out := filepath.Join(r.dir, "release")
	r.cli = filepath.Join(out, "nebula")
	if err := r.exec("node", "scripts/build-cli.mjs", "--dashboard-only"); err != nil {
		return fmt.Errorf("dashboard build: %w", err)
	}
	if r.name == "smoke" {
		if err := os.Mkdir(out, 0700); err != nil {
			return err
		}
		if err := r.buildCLI("", r.cli); err != nil {
			return err
		}
		other := filepath.Join(r.dir, "repeat")
		if err := r.buildCLI("", other); err != nil {
			return err
		}
		digest, err := checksum(other)
		if err != nil {
			return err
		}
		r.report.CLI, err = checksum(r.cli)
		if err != nil {
			return err
		}
		if digest != r.report.CLI {
			return errors.New("repeat CLI builds differ")
		}
	} else {
		// The existing release script also runs the self-build, compares
		// both deliverables byte-for-byte, and tests a fresh installation.
		if err := r.exec("node", "scripts/release.mjs", out); err != nil {
			return fmt.Errorf("self-build: %w", err)
		}
		r.report.CLI, err = checksum(r.cli)
		if err != nil {
			return err
		}
		r.report.SDK, err = checksum(filepath.Join(out, "nebula-sdk-"+release.Current().Version+".tgz"))
		if err != nil {
			return err
		}
	}
	m, err := r.manifest(r.cli)
	if err != nil {
		return err
	}
	if m != release.Current() {
		return errors.New("candidate differs from source release manifest")
	}
	r.report.Version = m.Version
	return nil
}

func (r *run) exec(name string, args ...string) error {
	_, err := r.command("", nil, name, args...)
	return err
}

func (r *run) buildCLI(dir, path string) error {
	flags := "-ldflags=-s -w"
	if dir != "" {
		// During development two compatible commits can share a version
		// label. Make the rollback identifiable in version and doctor.
		flags += " -X nebula/internal/release.version=prior-" + r.report.Baseline[:12]
	}
	_, err := r.command(dir, nil, "go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", flags, "-o", path, "./cmd/nebula")
	return err
}

func checksum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (r *run) manifest(path string) (release.Manifest, error) {
	var m release.Manifest
	b, err := r.command(r.dir, nil, path, "version", "--json")
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	return m, m.Validate()
}

func (r *run) previous(c *check) error {
	id, err := r.command("", nil, "git", "rev-parse", "--verify", "--end-of-options", r.baseline+"^{commit}")
	if err != nil {
		return errors.New("cannot resolve baseline; provide a trusted local commit with --baseline")
	}
	r.report.Baseline = strings.TrimSpace(string(id))
	if r.prior == "" {
		base := filepath.Join(r.dir, "base")
		archive := base + ".tar"
		if err := os.Mkdir(base, 0700); err != nil {
			return err
		}
		if err := r.exec("git", "archive", "-o", archive, r.report.Baseline, "go.mod", "go.sum", "cmd", "internal"); err != nil {
			return err
		}
		if err := r.exec("tar", "-xf", archive, "-C", base); err != nil {
			return err
		}
		const ui = "internal/dashboard/dist"
		if err := os.CopyFS(filepath.Join(base, ui), os.DirFS(ui)); err != nil {
			return err
		}
		r.prior = filepath.Join(r.dir, "prior")
		if err := r.buildCLI(base, r.prior); err != nil {
			return err
		}
	} else {
		r.prior, err = filepath.Abs(r.prior)
		if err != nil {
			return err
		}
	}
	m, err := r.manifest(r.prior)
	if err != nil {
		return err
	}
	current := release.Current()
	if m.History != current.History || m.Storage != current.Storage {
		return errors.New("prior CLI has incompatible history or storage epoch")
	}
	if _, err := release.Negotiate(current, m); err != nil {
		return err
	}
	r.report.Prior, err = checksum(r.prior)
	if err == nil && r.report.Prior == r.report.CLI {
		return errors.New("rollback requires a different prior CLI")
	}
	return err
}
