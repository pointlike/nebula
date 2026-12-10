package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "nebula:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, logs io.Writer) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(logs)
	flags.Usage = func() {
		fmt.Fprintln(logs, "usage: nebula run [flags] pipeline.ts")
		flags.PrintDefaults()
	}
	input := flags.String("input", "null", "JSON pipeline input")
	file := flags.String("file", "", "grant readText access to one UTF-8 file (up to 1 MiB)")
	timeout := flags.Duration("timeout", 30*time.Second, "execution timeout")
	if len(args) == 0 || args[0] != "run" {
		flags.Usage()
		return flag.ErrHelp
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		flags.Usage()
		return flag.ErrHelp
	}
	source, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return err
	}
	program, err := orchestration.Compile(flags.Arg(0), string(source))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := program.Run(ctx, json.RawMessage(*input), registry(*file, logs))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(result))
	return err
}

func registry(file string, logs io.Writer) engine.Registry {
	var logMu sync.Mutex
	steps := engine.Registry{
		"sha256": engine.Step(func(_ context.Context, text string) (string, error) {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(text))), nil
		}),
		"lineCount": engine.Step(func(_ context.Context, text string) (int, error) {
			n := strings.Count(text, "\n")
			if text != "" && !strings.HasSuffix(text, "\n") {
				n++
			}
			return n, nil
		}),
		"log": engine.Step(func(_ context.Context, message string) (any, error) {
			logMu.Lock()
			defer logMu.Unlock()
			_, err := fmt.Fprintln(logs, message)
			return nil, err
		}),
	}
	if file != "" {
		// The host supplies the path. Pipeline input never selects a host file.
		steps["readText"] = engine.Step(func(_ context.Context, _ any) (string, error) {
			f, err := os.Open(file)
			if err != nil {
				return "", err
			}
			defer f.Close()
			const limit = 1 << 20
			data, err := io.ReadAll(io.LimitReader(f, limit+1))
			if err != nil {
				return "", err
			}
			if len(data) > limit || !utf8.Valid(data) {
				return "", fmt.Errorf("expected UTF-8 text up to 1 MiB")
			}
			return string(data), nil
		})
	}
	return steps
}
