package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/orchestration"
)

type submission struct {
	ID      string                 `json:"id"`
	Program orchestration.Snapshot `json:"program"`
	Detach  bool                   `json:"detach,omitempty"`
}

func defaultServer() string {
	if env := os.Getenv("NEBULA_SERVER"); env != "" {
		return env
	}
	return "http://127.0.0.1:7331"
}
func client(ctx context.Context, server, path string, body any, out io.Writer) error {
	base, err := cluster.Endpoint(server)
	if err != nil {
		return err
	}
	method := "GET"
	var src io.Reader
	if body != nil {
		var data bytes.Buffer
		enc := json.NewEncoder(&data)
		// JSON posted to the coordinator isn't HTML. Expanding characters
		// like '<' could push an otherwise valid signal over its byte limit.
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return err
		}
		method, src = "POST", &data
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, src)
	if err != nil {
		return err
	}
	req.Header.Set("X-Nebula-Action", "schedule")
	req.Header.Set("Content-Type", "application/json")
	if key := os.Getenv("NEBULA_TOKEN"); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		return errors.New(strings.TrimSpace(string(b)))
	}
	_, err = io.Copy(out, resp.Body)
	return err
}
func submit(ctx context.Context, server, id, entry, root, input, priority, queue string, jobs int, timeout time.Duration, previews, detach bool, out io.Writer) error {
	p, err := orchestration.CaptureSubmission(ctx, entry, root, input)
	if err != nil {
		return err
	}
	if id == "" {
		id = "run-" + strings.ToLower(rand.Text()[:12])
	}
	p.Jobs, p.Timeout, p.Previews = jobs, timeout, previews
	p.Queue, p.Priority = queue, priority
	return client(ctx, server, "/api/submit", submission{id, p, detach}, out)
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
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if args[0] == "cluster" || args[0] == "explain" {
		if args[0] == "explain" && f.NArg() != 1 {
			return errors.New("usage: nebula explain RUN")
		}
		var buf bytes.Buffer
		if err := client(ctx, *server, "/api/cluster?run="+url.QueryEscape(f.Arg(0)), nil, &buf); err != nil {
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
