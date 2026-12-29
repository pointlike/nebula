package main

import (
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nebula/internal/project"
)

//go:embed templates templates/.gitignore
var starters embed.FS

func initProject(args []string, out, logs io.Writer) error {
	const usage = "usage: nebula init [DIR] [--template minimal|build|automation]"
	f := flag.NewFlagSet("init", flag.ContinueOnError)
	f.SetOutput(logs)
	kind := f.String("template", "minimal", "starter project: minimal, build or automation")
	f.Usage = func() {
		fmt.Fprintln(logs, usage)
		fmt.Fprintln(logs, "Create a project in DIR (default: current directory) without overwriting existing files.")
		f.PrintDefaults()
	}
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	dest := "."
	if len(pos) == 1 && pos[0] != "" {
		dest = pos[0]
	} else if len(pos) != 0 {
		return errors.New(usage)
	}
	var buildFlags string
	switch *kind {
	case "minimal", "automation":
	case "build":
		buildFlags = " --allow-read src --artifacts .nebula/objects --allow-exec"
	default:
		return fmt.Errorf("unknown template %q: expected minimal, build or automation", *kind)
	}

	dir, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	name := filepath.Base(dir)
	if !project.ValidID(name) {
		name = "starter"
	}
	if err := writeStarter(dir, name, *kind); err != nil {
		return fmt.Errorf("init %q: %w", dest, err)
	}

	var cd string
	if filepath.Clean(dest) != "." {
		cd = "  cd " + shellQuote(dir) + "\n"
	}
	_, err = fmt.Fprintf(out, `Created %s project %q. Try:

%s  nebula describe
  nebula check%s
  nebula dev build.ts --fixtures fixtures.json --once
  nebula run%s build.ts
`, *kind, name, cd, buildFlags, buildFlags)
	return err
}

func writeStarter(dir, name, kind string) (err error) {
	// Open one component at a time: reject directory symlinks, and keep
	// writes and cleanup relative to the same parent even if it is renamed.
	base := filepath.VolumeName(dir) + string(filepath.Separator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	// Remove only the entries we created, in reverse order. A replacement
	// at the same path or new contents in a directory must survive rollback.
	rollback := func(parent *os.Root, path string, created os.FileInfo) {
		if err != nil {
			now, statErr := parent.Lstat(path)
			if statErr == nil && os.SameFile(created, now) {
				err = errors.Join(err, parent.Remove(path))
			} else if !errors.Is(statErr, os.ErrNotExist) {
				err = errors.Join(err, statErr)
			}
		}
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(dir, base), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		info, statErr := root.Lstat(part)
		switch {
		case errors.Is(statErr, os.ErrNotExist):
			if err := root.Mkdir(part, 0755); err != nil {
				return err
			}
			created, err := root.Lstat(part)
			if err != nil {
				return err
			}
			defer rollback(root, part, created)
		case statErr != nil:
			return statErr
		case !info.IsDir():
			return fmt.Errorf("expected a directory, not a file or symlink: %s", part)
		}
		root, err = root.OpenRoot(part)
		if err != nil {
			return err
		}
		defer root.Close()
	}

	// Even a different manifest would make the project ambiguous. Install
	// the manifest last so a watching coordinator sees a complete project.
	for _, path := range []string{"nebula.json", "nebula.ts"} {
		if _, err := root.Lstat(path); err == nil {
			return fmt.Errorf("%s already exists", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	files := []string{
		".gitignore", "package.json", "tsconfig.json",
		kind + "/README.md", kind + "/build.ts", kind + "/build.test.ts", kind + "/fixtures.json",
	}
	if kind == "build" {
		// Keep pre-existing files out of the directory granted by --allow-read src.
		if err := root.Mkdir("src", 0755); err != nil {
			return err
		}
		created, err := root.Lstat("src")
		if err != nil {
			return err
		}
		defer rollback(root, "src", created)
		files = append(files, "build/src/hello.c")
	}
	if kind == "automation" {
		files = append(files, "automation/nebula.ts")
	} else {
		files = append(files, "nebula.json")
	}
	for _, path := range files {
		data, err := starters.ReadFile("templates/" + path)
		if err != nil {
			return err
		}
		target := strings.TrimPrefix(path, kind+"/")
		file, err := root.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		created, err := file.Stat()
		if err != nil {
			file.Close()
			return err
		}
		defer rollback(root, target, created)
		_, err = file.WriteString(strings.ReplaceAll(string(data), "__PROJECT__", name))
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}
