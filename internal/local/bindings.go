package local

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/provider"
	"nebula/internal/secrets"
)

const containerBindings = "/run/nebula-bindings"

var errBindingEnv = errors.New("binding environment name already in use")

type credentialFiles struct {
	session *secrets.Session
	dir     string
	env     map[string]string
}

func checkBindingEnv(requests []binding.Request, spec *Command) error {
	var env map[string]string
	if spec != nil {
		env = spec.Env
	}
	for i, req := range requests {
		if _, exists := env[req.Env]; exists {
			return errBindingEnv
		}
		if runtime.GOOS == "windows" {
			// The wire format is case-sensitive, Windows process env is not.
			for key := range env {
				if strings.EqualFold(req.Env, key) {
					return errBindingEnv
				}
			}
			for _, prior := range requests[:i] {
				if strings.EqualFold(req.Env, prior.Env) {
					return errBindingEnv
				}
			}
		}
	}
	return nil
}

// Acquire only after input materialization. A fresh sibling of the working
// copy is outside even a "." snapshot and cannot be supplied by an input.
func (r executor) bind(ctx context.Context, work workdir) (*credentialFiles, error) {
	dir, err := filepath.Abs(filepath.Join(work.tmp, "bindings"))
	if err != nil || strings.ContainsAny(dir, "\r\n") {
		return nil, engine.InvalidInput(errors.New("invalid private binding directory"))
	}
	if os.Mkdir(dir, 0700) != nil {
		return nil, errors.New("cannot create private binding directory")
	}
	session, err := r.Bindings.Acquire(ctx, r.bindings)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New(provider.Diagnostic(err))
	}
	files := &credentialFiles{session: session, dir: dir}
	visible := dir
	if r.container != nil {
		visible = containerBindings
	}
	files.env, err = session.Materialize(dir, visible)
	if err == nil && r.container != nil {
		err = prepareBind(session.Context(), dir)
	}
	if err != nil {
		_ = files.close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.InvalidInput(errors.New("cannot materialize requested bindings"))
	}
	return files, nil
}

func (f *credentialFiles) close() error {
	// Unlink before potentially slow revocation. The outer workdir cleanup
	// also removes a partially created directory on any setup failure.
	return errors.Join(os.RemoveAll(f.dir), f.session.Close())
}

func (f *credentialFiles) finish(parent context.Context, err error) error {
	// Only the session canceled the process. Report a fixed diagnostic,
	// not a private cancellation cause or a restartable preemption.
	if errors.Is(err, context.Canceled) && f.session.Context().Err() != nil && parent.Err() == nil {
		err = engine.InvalidResult(errors.New("credential expired or renewal failed during execution"))
	}
	if f.close() != nil && err == nil {
		return engine.InvalidResult(errors.New("command completed but binding cleanup failed"))
	}
	return err
}

// Tokenization preserves duplicate keys and doesn't round large numbers.
func decodedStrings(output []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(output))
	d.UseNumber()
	decoded := make([]byte, 0, len(output))
	for {
		token, err := d.Token()
		if err == io.EOF {
			return decoded, nil
		}
		if err != nil {
			return nil, err
		}
		s, ok := token.(string)
		if !ok {
			continue
		}
		decoded = append(decoded, s...)
		decoded = append(decoded, 0)
		// Command-line base64 tools can wrap a long value.
		if strings.ContainsAny(s, "\r\n") {
			for i := range len(s) {
				if s[i] != '\r' && s[i] != '\n' {
					decoded = append(decoded, s[i])
				}
			}
			decoded = append(decoded, 0)
		}
	}
}

// Check the bounded, valid JSON before exposing any of it to the engine.
func containsCredential(output []byte, values [][]byte) bool {
	if len(values) == 0 {
		return false
	}
	var decoded []byte
	if bytes.IndexByte(output, '\\') >= 0 {
		var err error
		decoded, err = decodedStrings(output)
		if err != nil {
			return true
		}
	}
	contains := func(value []byte) bool {
		return bytes.Contains(output, value) || bytes.Contains(decoded, value)
	}
	var encoded []byte
	check := func(value []byte) bool {
		if len(value) == 0 || len(value) > len(output) {
			return false
		}
		if contains(value) {
			return true
		}
		// Raw encodings match both padded and unpadded forms.
		encoded = base64.RawStdEncoding.AppendEncode(encoded[:0], value)
		if contains(encoded) {
			return true
		}
		if !bytes.ContainsAny(encoded, "+/") {
			return false
		}
		encoded = base64.RawURLEncoding.AppendEncode(encoded[:0], value)
		return contains(encoded)
	}
	for _, value := range values {
		// Shell command substitution strips trailing file newlines.
		trimmed := bytes.TrimRight(value, "\r\n")
		if check(value) || len(trimmed) != len(value) && check(trimmed) {
			return true
		}
	}
	return false
}
