package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"nebula/internal/binding"
)

type request struct {
	Protocol  int             `json:"protocol"`
	Operation string          `json:"operation"`
	Config    json.RawMessage `json:"config"`
	Secret    Selector        `json:"secret"`
	Lease     string          `json:"lease,omitempty"`
}

// Call exchanges one private request with a fresh copy of the pinned provider.
// Never expose process errors, output, or filesystem diagnostics to callers.
// An acquire that races cancellation may return a lease for cleanup only.
func (c Client) Call(ctx context.Context, operation string, secret Selector, lease string) (Result, error) {
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if c.Bundle == nil {
		return Result{}, errRequest
	}
	argv := c.Bundle.Provider(c.Name)
	if len(argv) == 0 || secret.Ref == "" || !utf8.ValidString(secret.Ref) || !utf8.ValidString(secret.Field) {
		return Result{}, errRequest
	}
	switch operation {
	case "resolve", "check", "acquire":
		if lease != "" {
			return Result{}, errRequest
		}
	case "renew", "revoke":
		if lease == "" || !utf8.ValidString(lease) {
			return Result{}, errRequest
		}
	default:
		return Result{}, errRequest
	}
	if len(c.Config) == 0 {
		c.Config = json.RawMessage(`{}`)
	}
	if !utf8.Valid(c.Config) || !bytes.HasPrefix(bytes.TrimSpace(c.Config), []byte("{")) {
		return Result{}, errRequest
	}
	data, err := json.Marshal(request{Protocol: 1, Operation: operation, Config: c.Config, Secret: secret, Lease: lease})
	if err != nil {
		return Result{}, errRequest
	}
	out, err := c.run(ctx, argv, append(data, '\n'))
	var result Result
	if err == nil {
		result, err = decodeResponse(operation, out)
	}
	if ctx.Err() != nil {
		return Result{Lease: result.Lease}, ctx.Err()
	}
	return result, err
}

func (c Client) run(ctx context.Context, argv []string, input []byte) (out []byte, err error) {
	root, err := filepath.Abs(os.TempDir())
	if err != nil {
		return nil, errProcess
	}
	tmp, err := os.MkdirTemp(root, "nebula-provider-")
	if err != nil {
		return nil, errProcess
	}
	defer func() {
		if os.RemoveAll(tmp) != nil {
			out, err = nil, errProcess
		}
	}()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "TMPDIR=" + tmp}
	for _, name := range c.Env {
		if !binding.ValidEnv(name) {
			return nil, errRequest
		}
		switch strings.ToUpper(name) {
		case "HOME", "TMPDIR", "PATH":
			return nil, errRequest
		}
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	work := filepath.Join(tmp, "bundle")
	if os.Mkdir(work, 0700) != nil || c.Bundle.Materialize(work) != nil {
		return nil, errProcess
	}
	return runProcess(ctx, work, env, argv, input)
}

func runProcess(ctx context.Context, work string, env, argv []string, input []byte) ([]byte, error) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	deadline, _ := child.Deadline() // Call always supplies a timeout
	stdout := responseBuffer{cancel: cancel}
	for delay := time.Millisecond; ; delay *= 2 {
		cmd := exec.CommandContext(child, argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = work, env
		cmd.Stdin, cmd.Stdout = bytes.NewReader(input), &stdout // nil stderr goes to the null device
		cmd.WaitDelay = min(100*time.Millisecond, max(time.Millisecond, time.Until(deadline)))
		configureProcess(cmd)
		err := cmd.Start()
		if err == nil {
			err = cmd.Wait()
			// A descendant may have kept a pipe open or survived the driver.
			_ = cmd.Cancel()
			if stdout.overflow {
				return nil, errResponse
			}
			if err != nil {
				return nil, errProcess
			}
			return stdout.buf.Bytes(), nil
		}
		// A concurrent fork can briefly inherit the extracted executable
		// open for writing. Retry only a refused start, never an operation.
		if !errors.Is(err, syscall.ETXTBSY) || delay > 8*time.Millisecond {
			return nil, errProcess
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

type responseBuffer struct {
	buf      bytes.Buffer
	cancel   context.CancelFunc
	overflow bool
}

func (w *responseBuffer) Write(p []byte) (int, error) {
	if len(p) > maxResponse-w.buf.Len() {
		w.overflow = true
		w.cancel()
		return 0, errResponse
	}
	return w.buf.Write(p)
}

// Keep small responses off io.Copy's default 32 KiB buffer. Expose only
// Write so that CopyBuffer still enforces the limit without recursing.
func (w *responseBuffer) ReadFrom(r io.Reader) (int64, error) {
	return io.CopyBuffer(struct{ io.Writer }{w}, r, make([]byte, 1024))
}
