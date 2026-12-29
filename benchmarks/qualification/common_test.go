// Package qualification exercises a built CLI in disposable installations.
// The opt-in runner supplies the binary and the environment for each drill.
package qualification

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func candidate(t *testing.T) string {
	t.Helper()
	path := os.Getenv("NEBULA_QUALIFY_CLI")
	if path == "" {
		t.Skip("run npm run qualify to provision an isolated release candidate")
	}
	if !filepath.IsAbs(path) {
		t.Fatal("expected an absolute candidate path")
	}
	return path
}

// Start a coordinator or agent and consume its output through shutdown.
// Only the isolated access test retains a copy to check for fixture values.
func startPeer(t *testing.T, ctx context.Context, cmd *exec.Cmd, prefix string, check func(string, string)) string {
	t.Helper()
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = time.Second
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = cmd.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, done := make(chan string, 1), make(chan error, 1)
	var output bytes.Buffer
	go func() {
		var stream io.Reader = pipe
		if check != nil {
			stream = io.TeeReader(pipe, &output)
		}
		scanner := bufio.NewScanner(stream)
		for scanner.Scan() {
			if value, ok := strings.CutPrefix(scanner.Text(), prefix); ok {
				ready <- value
				break
			}
		}
		close(ready)
		_, drainErr := io.Copy(io.Discard, stream)
		done <- errors.Join(scanner.Err(), drainErr, cmd.Wait())
	}()
	t.Cleanup(func() {
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("%s exit: %v", cmd.Args[1], err)
		}
		if check != nil {
			check("coordinator output", output.String())
		}
	})
	select {
	case value, ok := <-ready:
		if ok {
			return value
		}
	case <-ctx.Done():
	}
	t.Fatalf("%s stopped before readiness", cmd.Args[1])
	return ""
}
