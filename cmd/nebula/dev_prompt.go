package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"nebula/internal/dev"
	"nebula/internal/dev/watch"
	"nebula/internal/engine"
)

const devHelp = `mock ID JSON       return a step or child result
fail ID MESSAGE    inject one failed attempt
signal ID JSON     deliver a signal by invocation ID
advance DURATION   move virtual time, for example 500ms or 10m
input JSON         try a new input and clear overrides
reset              restore the file inputs, replies and clock
reload             recompile the pipeline and fixtures
help | quit`

type promptLine struct {
	text string
	err  error
}

func readPrompt(ctx context.Context, in io.Reader, lines chan<- promptLine) {
	defer close(lines)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		select {
		case lines <- promptLine{text: line}:
		case <-ctx.Done():
			return
		}
		if line == "quit" || line == "q" {
			return
		}
	}
	if err := scanner.Err(); err != nil {
		select {
		case lines <- promptLine{err: err}:
		case <-ctx.Done():
		}
	}
}

func (d *development) interact(ctx context.Context, w *watch.Watcher, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan promptLine)
	go readPrompt(ctx, in, lines)
	fmt.Fprintln(out, "Watching", d.entry, "· simulated only · type help for commands")
	var previous string
	for ctx.Err() == nil {
		if err := d.load(w); err != nil {
			if err.Error() != previous {
				fmt.Fprintln(out, err)
				previous = err.Error()
			}
		} else if previous != "" {
			fmt.Fprintln(out, "Reloaded")
			previous = ""
		}
		reload, err := d.prompt(ctx, w, lines, out)
		if err != nil || !reload {
			return err
		}
		if d.program != nil {
			fmt.Fprintln(out, "Reloading · overrides and virtual time reset")
		}
	}
	return nil
}

// One waiter owns the tracked closure until it has stopped. Prompt commands
// reuse the compiled program and never launch a second file watcher.
func (d *development) prompt(ctx context.Context, w *watch.Watcher, lines <-chan promptLine, out io.Writer) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	changed := make(chan error, 1)
	go func() {
		defer close(changed)
		if d.program != nil {
			changed <- w.Wait(ctx)
			return
		}
		// The missing file may be a brand-new import. Retry only while
		// compilation fails, without walking the repository.
		retry, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		err := w.Wait(retry)
		if errors.Is(err, context.DeadlineExceeded) {
			err = nil
		}
		changed <- err
	}()
	defer func() { cancel(); <-changed }()
	opt := d.options
	var report dev.Report
	again := d.program != nil
	for {
		if again {
			var err error
			report, err = d.simulate(ctx, opt, out)
			if err != nil && report.Status != "waiting" {
				fmt.Fprintln(out, err)
			}
			again = false
		}
		if d.program != nil {
			fmt.Fprint(out, "dev> ")
		}
		select {
		case <-ctx.Done():
			return false, nil
		case err := <-changed:
			if ctx.Err() != nil {
				return false, nil
			}
			return true, err
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			if line.err != nil {
				return false, line.err
			}
			switch line.text {
			case "q", "quit":
				return false, nil
			case "reload":
				return true, nil
			case "help", "?":
				fmt.Fprintln(out, devHelp)
				continue
			case "":
				continue
			}
			if d.program == nil {
				fmt.Fprintln(out, "Fix the files or type reload to retry.")
				continue
			}
			if line.text == "reset" {
				opt = d.options
			} else if err := devAction(line.text, report, &opt); err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			again = true
		}
	}
}

func devAction(line string, report dev.Report, opt *dev.Options) error {
	action, raw, _ := strings.Cut(line, " ")
	raw = strings.TrimSpace(raw)
	switch action {
	case "input":
		if !json.Valid([]byte(raw)) {
			return errors.New("expected input JSON")
		}
		opt.Input, opt.ThroughMs, opt.Overrides = json.RawMessage(raw), 0, nil
		return nil
	case "advance":
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 || d%time.Millisecond != 0 {
			return errors.New("expected a positive whole-millisecond duration, e.g. advance 10s")
		}
		opt.ThroughMs = report.NowMs + d.Milliseconds()
		return nil
	case "mock", "fail", "signal":
	default:
		return errors.New("unknown command; type help")
	}
	id, value, _ := strings.Cut(raw, " ")
	n, err := strconv.Atoi(strings.TrimPrefix(id, "#"))
	if err != nil {
		return errors.New("expected an invocation ID, e.g. mock 2 null")
	}
	value = strings.TrimSpace(value)
	var reply dev.Reply
	if action == "fail" {
		if value == "" {
			return errors.New("expected a failure message")
		}
		reply.Error = value
	} else {
		if !json.Valid([]byte(value)) {
			return errors.New("expected a JSON response")
		}
		reply.Output = json.RawMessage(value)
	}
	for i, c := range report.Calls {
		if c.ID != engine.ID(n) {
			continue
		}
		if c.Kind == "timer" || c.Status == "blocked" || (action == "signal") != (c.Kind == "signal") {
			return errors.New("use signal for a signal, advance for a timer, mock or fail for a step or child")
		}
		if opt.Overrides == nil {
			opt.Overrides = map[engine.ID][]dev.Reply{}
		}
		attempt := 0
		if c.Status == "missing" || c.Status == "retrying" {
			attempt = c.Attempts
			reply.AtMs = report.NowMs
		} else {
			// A replacement can change which calls later IDs refer to.
			for _, later := range report.Calls[i+1:] {
				delete(opt.Overrides, later.ID)
			}
		}
		list := opt.Overrides[c.ID]
		for len(list) < attempt {
			list = append(list, dev.Reply{Missing: true})
		}
		opt.Overrides[c.ID] = append(list[:attempt], reply)
		return nil
	}
	return fmt.Errorf("no call #%d in this pass", n)
}
