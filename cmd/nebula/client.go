package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/orchestration"
)

type submission struct {
	ID       string                 `json:"id"`
	Program  orchestration.Snapshot `json:"program"`
	Detach   bool                   `json:"detach,omitempty"`
	Envelope bool                   `json:"envelope,omitempty"`
}

const resultHeader = "X-Nebula-Result"

type savedLogin struct {
	Token   string `json:"token"`
	Session bool   `json:"session,omitempty"`
}

// Keep the default URL and its credentials in the same atomic update. Keys
// are complete validated coordinator URLs, including scheme, port and prefix.
type cliLogins struct {
	path    string
	Server  string                `json:"server,omitempty"`
	Servers map[string]savedLogin `json:"servers"`
}

func loadLogins() (cliLogins, error) {
	c := cliLogins{Servers: make(map[string]savedLogin)}
	dir := os.Getenv("NEBULA_CONFIG_DIR")
	if dir == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			// A headless invocation may not have a home directory. It can
			// still use an anonymous coordinator or an environment token.
			return c, nil
		}
		dir = filepath.Join(root, "nebula")
	}
	if !filepath.IsAbs(dir) {
		return c, errors.New("expected an absolute Nebula configuration directory")
	}
	c.path = filepath.Join(dir, "credentials.json")
	private := func(path string, kind os.FileMode) error {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode().Type() != kind || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			return fmt.Errorf("expected a private, non-symlink path: %s", path)
		}
		return nil
	}
	err := private(dir, os.ModeDir)
	if err == nil {
		err = private(c.path, 0)
	}
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		return c, err
	}
	if json.Unmarshal(data, &c) != nil || len(c.Servers) == 0 || c.Server != "" && c.Servers[c.Server].Token == "" {
		return cliLogins{}, errors.New("invalid Nebula credentials file")
	}
	return c, nil
}

func (c cliLogins) save() error {
	if c.path == "" {
		return errors.New("set NEBULA_CONFIG_DIR to save credentials")
	}
	if len(c.Servers) == 0 {
		return os.Remove(c.path)
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".credentials-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := errors.Join(json.NewEncoder(tmp).Encode(c), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.path)
}

func defaultServer() string {
	if env := os.Getenv("NEBULA_SERVER"); env != "" {
		return env
	}
	c, err := loadLogins()
	if err != nil {
		// Never silently direct credentials at loopback if the selected
		// server can't be determined from the user's saved configuration.
		return ""
	}
	if c.Server != "" {
		return c.Server
	}
	return "http://127.0.0.1:7331"
}

func coordinatorToken(base string) (string, error) {
	if key := os.Getenv("NEBULA_TOKEN"); key != "" {
		return key, nil
	}
	c, err := loadLogins()
	return c.Servers[base].Token, err
}

func coordinatorURL(server string) (string, error) {
	if server == "" {
		if _, err := loadLogins(); err != nil {
			return "", err
		}
	}
	return cluster.Endpoint(server)
}

func client(ctx context.Context, server, path string, body any, out io.Writer) error {
	data, err := coordinatorResponse(ctx, server, path, body)
	if err != nil {
		return err
	}
	defer data.Close()
	_, err = io.Copy(out, data)
	return err
}

func coordinatorResponse(ctx context.Context, server, path string, body any) (io.ReadCloser, error) {
	resp, key, err := callCoordinator(ctx, server, path, body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, coordinatorError(resp, key)
	}
	return resp.Body, nil
}

func callCoordinator(ctx context.Context, server, path string, body any) (*http.Response, string, error) {
	base, err := coordinatorURL(server)
	if err != nil {
		return nil, "", err
	}
	key, err := coordinatorToken(base)
	if err != nil {
		return nil, "", err
	}
	resp, err := coordinatorRequest(ctx, base, path, key, body)
	return resp, key, err
}

func coordinatorError(resp *http.Response, key string) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	message := strings.TrimSpace(string(b))
	if message == "" || key != "" && strings.Contains(message, key) {
		return fmt.Errorf("coordinator returned HTTP %d", resp.StatusCode)
	}
	return errors.New(message)
}

// Even a same-host redirect can select another port, or replay a password
// or submitted code in a POST body. Require the exact coordinator URL.
var coordinatorHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

func coordinatorRequest(ctx context.Context, base, path, key string, body any) (*http.Response, error) {
	method := "GET"
	var src io.Reader
	if body != nil {
		var data bytes.Buffer
		enc := json.NewEncoder(&data)
		// JSON posted to the coordinator isn't HTML. Expanding characters
		// like '<' could push an otherwise valid signal over its byte limit.
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return nil, err
		}
		method, src = "POST", &data
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, src)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Nebula-Action", "schedule")
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return coordinatorHTTP.Do(req)
}

func submit(ctx context.Context, server, entry, root, input, priority, queue string, jobs int, timeout time.Duration, jobsSet, previews, detach bool, out *runOutput) error {
	p, err := orchestration.CaptureSubmission(ctx, entry, root, input)
	if err != nil {
		return err
	}
	if out.ID == "" {
		out.ID = newRunID()
	}
	if jobsSet {
		p.Jobs = jobs
	}
	p.Timeout, p.Previews = cmp.Or(timeout, p.Timeout), previews
	p.Queue, p.Priority = cmp.Or(queue, p.Queue), cmp.Or(priority, p.Priority)
	// Missing selectors now mean "inherit". An older client omitted
	// authored selectors as well and relied on the run VM to find them.
	path := "/api/submit?selectors=captured"
	if p.Timeout == 0 {
		// Older coordinators require a positive budget and ignore the
		// query. New ones can distinguish inheritance from --timeout 30s.
		p.Timeout = orchestration.DefaultTimeout
		path += "&timeout=inherit"
	}
	// Older coordinators reject unknown body fields before launching. A
	// query parameter alone could silently downgrade to a raw user result.
	req := submission{ID: out.ID, Program: p, Detach: detach, Envelope: out.asJSON && !detach}
	return out.remote(ctx, server, path, req, detach)
}

func (o *runOutput) remote(ctx context.Context, server, path string, body any, detached bool) error {
	if !o.asJSON {
		return client(ctx, server, path, body, o.raw)
	}
	resp, key, err := callCoordinator(ctx, server, path, body)
	if err != nil {
		return o.coordinatorFailure(err)
	}
	defer resp.Body.Close()

	// Detached launches (including reruns) already have an unambiguous
	// HTTP 202 receipt. Attached launches require a protocol acknowledgement
	// outside the JSON body: any JSON object could be raw pipeline output.
	marked := resp.Header.Get(resultHeader) == "v1"
	failed := !detached && marked && resp.StatusCode == http.StatusUnprocessableEntity
	if resp.StatusCode/100 != 2 && !failed {
		return o.coordinatorFailure(coordinatorError(resp, key))
	}
	if !detached && !marked {
		return o.coordinatorFailure(errors.New("coordinator did not confirm structured results; check the run before retrying"))
	}
	var r runResult
	if decodeObject(resp.Body, &r) != nil || r.ID == "" || o.ID != "" && r.ID != o.ID || !r.validResponse(resp.StatusCode, detached) {
		return o.coordinatorFailure(errors.New("invalid execution result from coordinator; check the run before retrying"))
	}
	o.runResult = r
	if o.Error != nil {
		if key != "" && strings.Contains(o.Error.Message, key) {
			o.Error.Message = fmt.Sprintf("coordinator returned HTTP %d", resp.StatusCode)
		}
		return errors.New(o.Error.Message)
	}
	return nil
}

func (o *runOutput) coordinatorFailure(err error) error {
	o.Status, o.Error = "failed", &runFailure{"coordinator_failed", err.Error()}
	return err
}

func (r runResult) validResponse(code int, detached bool) bool {
	if detached {
		return code == http.StatusAccepted && r.Status == "accepted" && r.Result == nil && r.WaitingError == nil && r.Error == nil
	}
	switch r.Status {
	case "passed":
		return code == http.StatusOK && r.Result != nil && r.WaitingError == nil && r.Error == nil
	case "waiting":
		return code == http.StatusOK && r.Result == nil && r.WaitingError != nil && r.WakeAt > 0 && r.Error == nil
	case "failed":
		return code == http.StatusUnprocessableEntity && r.Result == nil && r.WaitingError == nil &&
			r.Error != nil && r.Error.Code == "execution_failed"
	}
	return false
}

type change struct {
	Action string `json:"action"`
	ID     string `json:"id"`
	Value  string `json:"value"`
}

func control(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(logs)
	server := f.String("server", defaultServer(), "coordinator URL")
	var path string
	if args[0] == "explain" {
		asJSON := f.Bool("json", false, "write compact JSON")
		pos, err := parseArgs(f, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 1 || pos[0] == "" {
			return errors.New("usage: nebula explain RUN [--json] [--server URL]")
		}
		path = "/api/explain?run=" + url.QueryEscape(pos[0])
		if *asJSON {
			return client(ctx, *server, path, nil, out)
		}
	} else if args[0] == "cluster" {
		pos, err := parseArgs(f, args[1:])
		if err != nil {
			return err
		}
		if len(pos) > 1 || len(pos) == 1 && pos[0] == "" {
			return errors.New("usage: nebula cluster [RUN] [--server URL]")
		}
		path = "/api/cluster?run="
		if len(pos) == 1 {
			path += url.QueryEscape(pos[0])
		}
	} else if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if path != "" {
		var buf bytes.Buffer
		if err := client(ctx, *server, path, nil, &buf); err != nil {
			return err
		}
		var snapshot json.RawMessage
		if err := json.Unmarshal(buf.Bytes(), &snapshot); err != nil {
			return err
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(snapshot)
	}
	n := 1
	if args[0] == "priority" {
		n = 2
	}
	if f.NArg() != n {
		return fmt.Errorf("expected %d arguments for %s", n, args[0])
	}
	return client(ctx, *server, "/api/control", change{args[0], f.Arg(0), f.Arg(1)}, out)
}
