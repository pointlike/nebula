package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"time"
	"unicode/utf8"

	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/resource"
)

const extensionStreamLimit = 1 << 20

// Extension binds a command from a loaded bundle. Only its immutable argv
// and request prefix are shared across attempts.
func (r Runner) Extension(b *extension.Bundle, name string) engine.Handler {
	argv := b.Command(name)
	prefix := []byte(fmt.Sprintf(`{"protocol":%d,"handler":%q,"input":`, extension.Protocol, name))
	return func(ctx context.Context, input json.RawMessage) (result engine.Result, err error) {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if len(argv) == 0 {
			return result, engine.InvalidInput(errors.New("unknown extension handler"))
		}
		if r.ContainerOnly {
			return result, engine.InvalidInput(errors.New("extension requires host execution"))
		}
		e, err := r.prepare(ctx, name, nil)
		if err != nil {
			return result, engine.InvalidInput(err)
		}
		if !utf8.Valid(input) || !json.Valid(input) {
			return result, engine.InvalidInput(errors.New("extension input must be one UTF-8 JSON value"))
		}

		setup := time.Now()
		dir, err := e.materialize(ctx, nil)
		if err != nil {
			return result, errors.New("cannot create extension workspace")
		}
		result.Usage = &resource.Usage{}
		var files *credentialFiles
		defer func(parent context.Context) {
			start := time.Now()
			if files != nil {
				err = files.finish(parent, err)
				if err != nil {
					result.Output = nil
				}
			}
			if cleanup := dir.close(); cleanup != nil {
				failure := errors.New("cannot clean up extension workspace")
				if err == nil {
					result.Output, err = nil, engine.InvalidResult(failure)
				} else {
					err = errors.Join(err, failure)
				}
			}
			result.Usage.CleanupUs += time.Since(start).Microseconds()
		}(ctx)
		// HOME and TMPDIR must still resolve after chdir into the bundle.
		if !filepath.IsAbs(dir.tmp) {
			home, err := filepath.Abs(dir.tmp)
			if err != nil {
				return result, errors.New("cannot resolve extension workspace")
			}
			dir.tmp = home
		}
		if err := b.Materialize(dir.work); err != nil {
			return result, errors.New("cannot materialize extension bundle")
		}
		p := hostProcess{argv: argv}
		if len(e.bindings) != 0 {
			files, err = e.bind(ctx, dir)
			if err != nil {
				return result, err
			}
			ctx, p.env = files.session.Context(), files.env
		} else {
			p.stderr = &extensionStream{dst: r.streams(ctx).stderr, left: extensionStreamLimit}
		}

		// The handler is a validated public name and the key is hex or
		// empty. Preserve the original JSON bytes, including large numbers.
		suffix := fmt.Sprintf(`,"idempotencyKey":%q}`+"\n", engine.IdempotencyKey(ctx))
		request := net.Buffers{prefix, input, []byte(suffix)}
		var output bytes.Buffer
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		stdout := &extensionStream{dst: &output, left: extensionStreamLimit, cancel: cancel}
		p.stdin, p.stdout = &request, stdout
		result.Usage.SetupUs = time.Since(setup).Microseconds()
		cmd, err := p.run(child, dir, result.Usage)
		if cmd != nil && errors.Is(err, exec.ErrWaitDelay) {
			// A descendant held a pipe open after the driver exited.
			_ = cmd.Cancel()
		}
		if stdout.truncated {
			return result, engine.InvalidResult(errors.New("extension stdout exceeds 1 MiB"))
		}
		if err != nil {
			return result, extensionFailure(ctx, cmd, err)
		}
		if !utf8.Valid(output.Bytes()) || !json.Valid(output.Bytes()) {
			return result, engine.InvalidResult(errors.New("extension stdout must be one UTF-8 JSON value"))
		}
		if files != nil && containsCredential(output.Bytes(), files.session.Values()) {
			return result, engine.InvalidResult(errors.New("extension output contains a bound credential"))
		}
		result.Output = bytes.TrimSpace(output.Bytes())
		return result, nil
	}
}

// A successful exit wins a race with late cancellation. Pipe or governor
// failures after that point must not turn a completed effect into a retry.
// Don't forward argv, private paths or protocol bytes in diagnostics.
func extensionFailure(ctx context.Context, cmd *exec.Cmd, err error) error {
	if cmd != nil && cmd.ProcessState == nil {
		return engine.ErrIndeterminate
	}
	if cmd != nil && cmd.ProcessState.Success() {
		return engine.InvalidResult(errors.New("extension completed but result collection or cleanup failed"))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if engine.IsInvalidInput(err) {
		return engine.InvalidInput(errors.New("extension resource limits failed"))
	}
	if cmd == nil {
		return errors.New("cannot start extension command")
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit
	}
	return engine.ErrIndeterminate
}

// Drain both pipes even when logs are truncated or their sink fails. Only
// stdout overflow is fatal: stop the process group even for an endless writer.
type extensionStream struct {
	dst       io.Writer
	left      int
	cancel    context.CancelFunc
	truncated bool
}

func (s *extensionStream) Write(p []byte) (int, error) {
	n := min(len(p), s.left)
	if n > 0 && s.dst != nil {
		_, _ = s.dst.Write(p[:n])
	}
	s.left -= n
	if n < len(p) && !s.truncated {
		s.truncated = true
		if s.cancel != nil {
			s.cancel()
		}
	}
	return len(p), nil
}

// A small request shouldn't allocate io.Copy's 32 KiB buffer per pipe.
// Expose only Write to CopyBuffer to avoid recursion through ReadFrom.
func (s *extensionStream) ReadFrom(r io.Reader) (int64, error) {
	return io.CopyBuffer(struct{ io.Writer }{s}, r, make([]byte, 4096))
}
