package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"time"

	"nebula/internal/environment"
	"nebula/internal/oci"
	"nebula/internal/orchestration"
	"nebula/internal/scheduler"
)

func (b *buildOptions) processFlags(f *flag.FlagSet) {
	f.BoolVar(&b.allowExec, "allow-exec", false, "allow trusted pipelines to run host processes")
	f.StringVar(&b.containerRuntime, "container-runtime", "", "grant isolated process execution using podman or docker")
	f.BoolVar(&b.network, "allow-container-network", false, "allow containers to request bridge networking")
}

func (b *buildOptions) environmentFlags(f *flag.FlagSet) {
	b.processFlags(f)
	f.Func("environment", "replace a named environment with the host (NAME=host, requires --allow-exec; repeatable)", func(value string) error {
		name, target, _ := strings.Cut(value, "=")
		if !environment.ValidName(name) || target != "host" {
			return errors.New("expected NAME=host")
		}
		if slices.Contains(b.hostOverrides, name) {
			return fmt.Errorf("duplicate environment override %q", name)
		}
		b.hostOverrides = append(b.hostOverrides, name)
		return nil
	})
}

func (b buildOptions) validateGrants() error {
	switch {
	case b.containerRuntime != "" && b.containerRuntime != "podman" && b.containerRuntime != "docker":
		return errors.New("--container-runtime must be podman or docker")
	case b.network && b.containerRuntime == "":
		return errors.New("--allow-container-network requires --container-runtime")
	case len(b.hostOverrides) != 0 && !b.allowExec:
		return errors.New("--environment NAME=host requires --allow-exec")
	}
	return nil
}

func (b buildOptions) resolve(ctx context.Context, spec environment.Spec, req scheduler.Requirements) (environment.Pin, error) {
	p := environment.Pin{Version: 1, Arch: cmp.Or(req.Arch, runtime.GOARCH)}
	if slices.Contains(b.hostOverrides, spec.Name) {
		p.Executor, p.OS = "host", cmp.Or(req.OS, runtime.GOOS)
	} else {
		if b.containerRuntime == "" {
			return p, errors.New("container execution requires --container-runtime podman or docker")
		}
		if spec.Network == "bridge" && !b.network {
			return p, errors.New("bridge networking requires --allow-container-network")
		}
		if req.OS != "" && req.OS != "linux" {
			return p, errors.New("containers require a Linux worker")
		}
		p.Executor, p.OS, p.Network = "container", "linux", spec.Network
		image, err := oci.Resolve(ctx, b.containerRuntime, spec.Image, p.Arch)
		if err != nil {
			return p, err
		}
		p.Image = image
	}
	spec.Pin = &p
	return p, spec.CheckPin()
}

func envCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	usage := errors.New("usage: nebula env list|check [flags] [file.ts] | nebula env inspect [flags] NAME [file.ts]")
	if len(args) == 0 {
		return usage
	}
	flags := flag.NewFlagSet("env "+args[0], flag.ContinueOnError)
	flags.SetOutput(logs)
	root := flags.String("module-root", "", "root for local imports (default: entry directory)")
	var b buildOptions
	switch args[0] {
	case "list", "inspect":
	case "check":
		b.environmentFlags(flags)
	default:
		return usage
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if err := b.validateGrants(); err != nil {
		return err
	}
	inspect := args[0] == "inspect"
	files := flags.Args()
	if inspect {
		if len(files) == 0 {
			return usage
		}
		files = files[1:]
	}
	if len(files) > 1 {
		return usage
	}
	entry := "environments.ts"
	if len(files) == 1 {
		entry = files[0]
	}
	specs, err := orchestration.Environments(ctx, entry, *root)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if inspect {
		for _, spec := range specs {
			if spec.Name == flags.Arg(0) {
				return encoder.Encode(spec)
			}
		}
		return fmt.Errorf("environment %q not declared at module initialization", flags.Arg(0))
	}
	if args[0] == "check" {
		if len(specs) == 0 {
			return errors.New("no environments declared at module initialization")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		for i, spec := range specs {
			pin, err := b.resolve(ctx, spec, scheduler.Requirements{})
			if err == nil && pin.Executor == "container" {
				err = oci.Check(ctx, b.containerRuntime, pin)
			}
			if err != nil {
				return fmt.Errorf("environment %q: %w", spec.Name, err)
			}
			specs[i].Pin = &pin
		}
	}
	return encoder.Encode(specs)
}
