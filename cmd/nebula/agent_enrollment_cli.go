package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"nebula/internal/binding"
	"nebula/internal/cluster"
	"nebula/internal/project"
)

const (
	defaultAgentDir = ".nebula-agent"
	agentKeyFile    = "agent-credentials.json"
)

type agentCredentials struct {
	Server string `json:"server"`
	ID     string `json:"id"`
	Key    string `json:"key"`
}

// Agent state is independent of the admin CLI login. A damaged, misbound
// or insecure credential file is never a reason to try a shared token.
func loadAgentCredentials(dir, server, id string) (agentCredentials, error) {
	path := filepath.Join(dir, agentKeyFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return agentCredentials{}, nil
	}
	if err != nil {
		return agentCredentials{}, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return agentCredentials{}, errors.New("expected a private, non-symlink agent credential file")
	}
	if err := checkAgentDir(dir); err != nil {
		return agentCredentials{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return agentCredentials{}, err
	}
	defer f.Close()
	var saved agentCredentials
	if decodeObject(io.LimitReader(f, 8192), &saved) != nil || !project.ValidID(saved.ID) || saved.ID == "local" ||
		!validAgentSecret(saved.Key, agentKeyPrefix) {
		return agentCredentials{}, errors.New("invalid agent credential file")
	}
	if saved.Server != server || id != "" && saved.ID != id {
		return agentCredentials{}, errors.New("agent credentials are for a different coordinator or name; check --dir")
	}
	return saved, nil
}

func checkAgentDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return errors.New("expected a private, non-symlink agent directory")
	}
	return nil
}

// Persist before redeeming the one-time token. If the response is lost,
// the worker still has its only key and a retry uses the same digest.
func (a agentCredentials) save(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := checkAgentDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, agentKeyFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(f).Encode(a), f.Sync(), f.Close()); err != nil {
		os.Remove(path)
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(parent.Sync(), parent.Close())
}

func agentHTTPClient(endpoint, cert, key string) (*http.Client, error) {
	client := &http.Client{CheckRedirect: coordinatorHTTP.CheckRedirect}
	if cert != "" || key != "" {
		if cert == "" || key == "" || !strings.HasPrefix(endpoint, "https://") {
			return nil, errors.New("agent mTLS requires HTTPS and both --tls-cert and --tls-key")
		}
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, err
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
		client.Transport = transport
	}
	return client, nil
}

func registrationCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	const route = "/api/admin/agents"
	op := args[0]
	cli := adminCLI{out: out}
	needsPool := op == "invite" || op == "move"
	usage := "ID"
	if needsPool {
		usage += " --pool NAME"
	}
	f := cli.flags("agent "+op, usage, logs)
	var pool, ttl string
	if needsPool {
		f.Func("pool", "destination pool", fleetValue(&pool))
	}
	if op == "invite" {
		f.Func("ttl", "lifetime of the one-time token (default 15m, maximum 1h)", fleetValue(&ttl))
	}
	pos, err := parseArgs(f, args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 1 || !project.ValidID(pos[0]) || pos[0] == "local" || needsPool && !project.ValidID(pool) {
		return fmt.Errorf("usage: nebula agent %s %s", op, usage)
	}
	if cli.server == "" {
		cli.server = defaultServer()
	}
	if op == "invite" {
		body := map[string]string{"id": pos[0], "pool": pool, "ttl": ttl}
		invite, err := fleetResponse[enrollment](ctx, cli.server, route+"/enroll", body)
		if err != nil {
			return err
		}
		if cli.json {
			return json.NewEncoder(out).Encode(invite)
		}
		_, err = fmt.Fprintln(out, invite.Token)
		return err
	}
	agents, err := fleetResponse[[]agentRegistration](ctx, cli.server, route, nil)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.ID != pos[0] || a.Source != "enrolled" {
			continue
		}
		edit := agentChange{ID: a.ID, Version: a.Version, Action: op, Pool: pool}
		if _, err := fleetResponse[bool](ctx, cli.server, route, edit); err != nil {
			return err
		}
		if cli.json {
			return json.NewEncoder(out).Encode(edit)
		}
		_, err = fmt.Fprintf(out, "Agent %s: %s applied\n", a.ID, op)
		return err
	}
	return fmt.Errorf("no enrolled agent %q", pos[0])
}

func enrollCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("agent enroll", flag.ContinueOnError)
	f.SetOutput(logs)
	server := f.String("server", "", "coordinator URL")
	name := f.String("name", "", "agent ID on the enrollment token")
	pool := f.String("pool", "", "require the assigned pool to match")
	env := f.String("token-env", "", "environment variable containing the single-use token")
	dir := f.String("dir", defaultAgentDir, "private agent state directory; reuse with agent --connect")
	cert := f.String("tls-cert", "", "client certificate for the coordinator")
	keyFile := f.String("tls-key", "", "client private key")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !project.ValidID(*name) || *name == "local" || *pool != "" && !project.ValidID(*pool) ||
		!binding.ValidEnv(*env) || *dir == "" || *server == "" {
		return errors.New("usage: nebula agent enroll --server URL --name ID --token-env VAR [--dir DIR] [--pool POOL]")
	}
	token := os.Getenv(*env)
	if !validAgentSecret(token, enrollmentPrefix) {
		return errors.New("expected a single-use enrollment token in the specified environment variable")
	}
	endpoint, err := cluster.Endpoint(*server)
	if err != nil {
		return err
	}
	client, err := agentHTTPClient(endpoint, *cert, *keyFile)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	saved, err := loadAgentCredentials(*dir, endpoint, *name)
	if err != nil {
		return err
	}
	if saved.Key == "" {
		saved = agentCredentials{Server: endpoint, ID: *name, Key: agentSecret(agentKeyPrefix)}
		if err := saved.save(*dir); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := json.Marshal(enrollmentRequest{ID: *name, Pool: *pool, KeyHash: agentHash(saved.Key)})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/api/agent/enroll", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("could not contact the coordinator for enrollment; check the URL and TLS settings")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("agent enrollment failed: HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	var result struct{ ID, Pool string }
	if decodeObject(io.LimitReader(resp.Body, 4096), &result) != nil || result.ID != *name || !project.ValidID(result.Pool) ||
		*pool != "" && result.Pool != *pool {
		return errors.New("invalid agent enrollment response")
	}
	_, err = fmt.Fprintf(out, "Enrolled agent %s in pool %s. Reuse --dir %s with agent --connect.\n", result.ID, result.Pool, *dir)
	return err
}
