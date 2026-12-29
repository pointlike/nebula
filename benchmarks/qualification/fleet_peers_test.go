package qualification

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fleetTest struct {
	t                            *testing.T
	ctx                          context.Context
	binary, root, admin, standby string
	router                       *httptest.Server
	peers                        []func(crash bool)
}

func fleetCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fleetTest) fleetAwait(what string, ready func() bool) {
	f.t.Helper()
	deadline := time.After(15 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-f.ctx.Done():
			f.t.Fatal(f.ctx.Err())
		case <-deadline:
			f.t.Fatalf("timeout waiting for %s", what)
		case <-tick.C:
		}
	}
}

// Use one short-lived loopback identity for the router and both replicas.
// The test client and CLI processes verify it on both sides of the proxy.
func fleetTLS(t *testing.T, dir string) *tls.Config {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	fleetCheck(t, err)
	now := time.Now()
	cert := &x509.Certificate{
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	fleetCheck(t, err)
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	fleetCheck(t, err)
	fleetCheck(t, os.WriteFile(filepath.Join(dir, "tls.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	fleetCheck(t, os.WriteFile(filepath.Join(dir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}), 0600))
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

func fleetStart(t *testing.T, ctx context.Context, binary, root, dsn string) *fleetTest {
	t.Helper()
	live := filepath.Join(root, "live")
	data := filepath.Join(live, "data")
	identity := fleetTLS(t, live)
	mux := http.NewServeMux()
	f := &fleetTest{t: t, ctx: ctx, binary: binary, root: root, admin: rand.Text(), router: httptest.NewUnstartedServer(mux)}
	f.router.TLS = identity
	f.router.StartTLS()
	t.Cleanup(f.fleetStop)
	client := f.router.Client()
	client.Timeout = 4 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	builder, checker := rand.Text(), rand.Text()
	replica := func(id string) string {
		t.Helper()
		return f.fleetPeer(id, []string{
			"NEBULA_TOKEN=" + f.admin, "BUILDER_TOKEN=" + builder, "CHECKER_TOKEN=" + checker,
			"NEBULA_POSTGRES_URL=" + dsn, "NEBULA_S3_ACCESS_KEY=" + os.Getenv("AWS_ACCESS_KEY_ID"),
			"NEBULA_S3_SECRET_KEY=" + os.Getenv("AWS_SECRET_ACCESS_KEY"),
		}, "serve", "--listen", "127.0.0.1:0", "--postgres", "--replica", id,
			"--config", filepath.Join(data, "config.json"), "--s3-config", filepath.Join(data, "s3.json"),
			"--tls-cert", filepath.Join(live, "tls.crt"), "--tls-key", filepath.Join(live, "tls.key"),
			"--metrics", "--artifacts", "cache", "--no-local-exec", "--allow-exec")
	}
	first := replica("one")
	f.fleetAwait("initial election", func() bool { return f.fleetProbe(first+"/leaderz") == 204 })
	f.standby = replica("two")
	f.fleetAwait("live standby", func() bool { return f.fleetProbe(f.standby+"/livez") == 204 })
	if f.fleetProbe(f.standby+"/leaderz") != 503 || f.fleetProbe(f.standby+"/api/cluster") != 503 {
		t.Fatal("standby serving before promotion")
	}

	// Probe on every request, including WebSocket upgrades and reconnects.
	var routes []*httputil.ReverseProxy
	bases := []string{first, f.standby}
	for _, base := range bases {
		target, err := url.Parse(base)
		fleetCheck(t, err)
		p := httputil.NewSingleHostReverseProxy(target)
		p.Transport = client.Transport
		p.ErrorLog = log.New(io.Discard, "", 0)
		routes = append(routes, p)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		for i, base := range bases {
			if f.fleetProbe(base+"/leaderz") == 204 {
				routes[i].ServeHTTP(w, r)
				return
			}
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	agent := func(name, label, token string) {
		t.Helper()
		f.fleetPeer(name, []string{"NEBULA_AGENT_TOKEN=" + token}, "agent", "--name", name,
			"--dir", filepath.Join(data, name), "--connect", f.router.URL, "--labels", label, "--slots", "1", "--allow-exec")
	}
	agent("builder", "compiler", builder)
	agent("checker", "verifier", checker)
	return f
}

// Explicit environments keep server secrets and test backend access out of workers.
func (f *fleetTest) fleetCommand(ctx context.Context, name string, env []string, args ...string) *exec.Cmd {
	f.t.Helper()
	dir := filepath.Join(f.root, "live", name)
	fleetCheck(f.t, os.MkdirAll(dir, 0700))
	cmd := exec.CommandContext(ctx, f.binary, args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir,
		"NEBULA_CONFIG_DIR=" + filepath.Join(dir, "config"), "SSL_CERT_FILE=" + filepath.Join(f.root, "live", "tls.crt")}, env...)
	return cmd
}

func (f *fleetTest) fleetCLI(args ...string) []byte {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	cmd := f.fleetCommand(ctx, "client", []string{"NEBULA_TOKEN=" + f.admin, "NEBULA_SERVER=" + f.router.URL}, args...)
	cmd.Stderr = io.Discard
	b, err := cmd.Output()
	if err != nil {
		f.t.Fatalf("nebula %s: %v", args[0], err)
	}
	return b
}

func (f *fleetTest) fleetPeer(name string, env []string, args ...string) string {
	t := f.t
	t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	cmd := f.fleetCommand(ctx, name, env, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	logs, err := cmd.StderrPipe()
	fleetCheck(t, err)
	fleetCheck(t, cmd.Start())
	address := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		// Read only the bound address; never forward peer diagnostics.
		lines := bufio.NewScanner(logs)
		for lines.Scan() {
			if addr, ok := strings.CutPrefix(lines.Text(), "Nebula replica "+name+": https://127.0.0.1:"); ok {
				address <- "https://127.0.0.1:" + addr
				break
			}
		}
		close(address)
		io.Copy(io.Discard, logs)
		done <- cmd.Wait()
	}()
	f.peers = append(f.peers, func(crash bool) {
		if crash {
			fleetCheck(t, cmd.Process.Kill())
		} else {
			cancel()
		}
		err := <-done
		cancel()
		if cmd.ProcessState.Success() == crash {
			t.Errorf("unexpected %s exit: %v", name, err)
		}
	})
	if args[0] == "serve" {
		select {
		case addr := <-address:
			if addr != "" {
				return addr
			}
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
		t.Fatalf("replica %s did not announce a TLS listener", name)
	}
	return ""
}

func (f *fleetTest) fleetKillLeader() {
	f.t.Helper()
	f.peers[0](true)
	f.peers = f.peers[1:]
}

func (f *fleetTest) fleetStop() {
	for _, stop := range slices.Backward(f.peers) {
		stop(false)
	}
	f.peers = nil
	f.router.Close()
}

func (f *fleetTest) fleetProbe(addr string) int {
	req, err := http.NewRequestWithContext(f.ctx, "GET", addr, nil)
	if err != nil {
		return 0
	}
	res, err := f.router.Client().Do(req)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

func (f *fleetTest) fleetGet(path, token string, want ...int) []byte {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.ctx, "GET", f.router.URL+path, nil)
	fleetCheck(f.t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.router.Client().Do(req)
	fleetCheck(f.t, err)
	defer resp.Body.Close()
	if !slices.Contains(want, resp.StatusCode) {
		f.t.Fatalf("GET %s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		return nil
	}
	b, err := io.ReadAll(resp.Body)
	fleetCheck(f.t, err)
	return b
}
