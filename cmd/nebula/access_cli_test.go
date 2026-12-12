package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func isolateAccessCLI(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "nebula")
	t.Setenv("NEBULA_CONFIG_DIR", dir)
	t.Setenv("NEBULA_SERVER", "")
	t.Setenv("NEBULA_TOKEN", "")
	return filepath.Join(dir, "credentials.json")
}

func runAccessCLI(t *testing.T, input string, wantOK bool, args ...string) string {
	t.Helper()
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	_, err = io.WriteString(w, input)
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = old }()
	var out, logs bytes.Buffer
	err = accessCommand(t.Context(), args, &out, &logs)
	if secret := strings.TrimSpace(input); secret != "" && strings.Contains(fmt.Sprint(out.String(), logs.String(), err), secret) {
		t.Fatal("stdin credential disclosed in command output or error")
	}
	if (err == nil) != wantOK {
		t.Fatalf("%v: err=%v, out=%q, logs=%q", args, err, out.String(), logs.String())
	}
	return strings.TrimSpace(out.String())
}

func TestAccessCLIPerServerLogins(t *testing.T) {
	path := isolateAccessCLI(t)
	server := func(token, name string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get("Authorization")
			if r.Method != "GET" {
				t.Error("attempted to revoke a personal token")
			}
			switch {
			case key == "Bearer "+token && r.URL.Path == "/api/me":
				fmt.Fprintf(w, `{"name":%q,"admin":false}`, name)
			case key == "Bearer env-key":
				fmt.Fprint(w, `{"name":"system:admin"}`)
			case key == "Bearer rejected":
				http.Error(w, "invalid "+key, 401)
			case key == "Bearer malformed":
				fmt.Fprint(w, `{"name":"user:alice"} invalid`)
			case key == "Bearer unverified":
				fmt.Fprint(w, `{"name":"system:admin","managed":false}`)
			case key == "":
				http.Error(w, "missing credential", 401)
			default:
				t.Error("credential sent to a different server or prefix")
				http.Error(w, "wrong origin", 403)
			}
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	first := server("first-key", "user:alice")
	second := server("second-key", "user:bob")
	runAccessCLI(t, "first-key\r\n", true, "login", first+"/")
	if got := runAccessCLI(t, "", true, "whoami"); !strings.Contains(got, "user:alice") {
		t.Fatal(got)
	}
	runAccessCLI(t, "", false, "whoami", "--server", second)
	runAccessCLI(t, "", false, "whoami", "--server", first+"/different")
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && (dir.Mode().Perm() != 0700 || old.Mode().Perm() != 0600) {
		t.Fatalf("unsafe permissions: %v %v", dir.Mode(), old.Mode())
	}
	t.Setenv("NEBULA_TOKEN", "env-key")
	runAccessCLI(t, "second-key", true, "login", "--server", second)
	now, err := os.Stat(path)
	if err != nil || os.SameFile(old, now) || defaultServer() != second {
		t.Fatalf("login did not atomically switch servers: %v", err)
	}
	runAccessCLI(t, "rejected", false, "login", first)
	runAccessCLI(t, "malformed", false, "login", first)
	runAccessCLI(t, "unverified", false, "login", first)
	if got := runAccessCLI(t, "", true, "whoami"); !strings.Contains(got, "system:admin") {
		t.Fatal(got)
	}
	t.Setenv("NEBULA_TOKEN", "")
	var out bytes.Buffer
	if err := client(t.Context(), defaultServer(), "/api/me", nil, &out); err != nil || !strings.Contains(out.String(), "user:bob") {
		t.Fatalf("shared CLI client did not keep the verified login: %v %s", err, out.String())
	}
	t.Setenv("NEBULA_SERVER", first)
	if got := runAccessCLI(t, "", true, "whoami"); !strings.Contains(got, "user:alice") {
		t.Fatal(got)
	}
	runAccessCLI(t, "", true, "logout")
	runAccessCLI(t, "", false, "whoami")
	runAccessCLI(t, "", true, "whoami", "--server="+second)
	runAccessCLI(t, "", true, "logout", second)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credentials file after logout: %v", err)
	}
}

func TestAccessCLIPasswordSession(t *testing.T) {
	path := isolateAccessCLI(t)
	t.Setenv("NEBULA_TOKEN", "admin")
	const password = " spaces preserved "
	revoked := make(chan struct{}, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.URL.Path == "/auth/login" && r.Method == "POST" && auth == "":
			var body struct {
				Name, Password string
				CLI            bool
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || !body.CLI || body.Name != "alice" || body.Password != password {
				t.Error("invalid password exchange")
			}
			fmt.Fprint(w, `{"secret":"session-key"}`)
		case r.URL.Path == "/api/me" && auth == "Bearer session-key":
			fmt.Fprint(w, `{"name":"user:alice"}`)
		case r.URL.Path == "/auth/logout" && r.Method == "POST" && auth == "Bearer session-key":
			revoked <- struct{}{}
			fmt.Fprint(w, `true`)
		default:
			t.Error("unexpected request or credential", r.URL)
			http.Error(w, "access denied", 403)
		}
	}))
	defer s.Close()
	if got := runAccessCLI(t, password+"\n", true, "login", s.URL, "--user", "alice"); strings.Contains(got, "session-key") {
		t.Fatal("session secret in output")
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte(password)) || bytes.Contains(data, []byte("admin")) {
		t.Fatalf("unexpected stored credentials: %v", err)
	}
	runAccessCLI(t, "", true, "logout")
	if len(revoked) != 1 {
		t.Fatal("session was not revoked")
	}
}

func TestAccessCLIRejectsRedirectsAndUnsafeCredentials(t *testing.T) {
	path := isolateAccessCLI(t)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed redirect or used unsafe credentials")
	}))
	defer sink.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	runAccessCLI(t, "piped-token", false, "login", redirect.URL)
	runAccessCLI(t, "piped-password", false, "login", "--user", "alice", redirect.URL)
	t.Setenv("NEBULA_TOKEN", "env-token")
	runAccessCLI(t, "", false, "whoami", "--server", redirect.URL)
	t.Setenv("NEBULA_TOKEN", "")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed login created a credentials file")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"server":%q,"servers":{%q:{"token":"private"}}}`, sink.URL, sink.URL)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	runAccessCLI(t, "", false, "whoami", "--server", sink.URL)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".bak", path); err != nil {
		t.Fatal(err)
	}
	runAccessCLI(t, "", false, "whoami", "--server", sink.URL)
}

func TestAccessCLICommands(t *testing.T) {
	isolateAccessCLI(t)
	t.Setenv("NEBULA_TOKEN", "admin")
	changes := make(chan map[string]any, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin" || r.Header.Get("X-Nebula-Action") == "" {
			t.Error("missing coordinator headers")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/access":
			var change map[string]any
			if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
				t.Error(err)
			}
			changes <- change
			if change["op"] == "issue" {
				fmt.Fprint(w, `{"token":{"id":"a"},"secret":"one-time"}`)
			} else {
				fmt.Fprint(w, `true`)
			}
		case "GET /api/access":
			fmt.Fprint(w, `{"accounts":[{"name":"user:alice"},{"name":"service:ci"}],"teams":["team:eng"]}`)
		case "GET /api/tokens":
			fmt.Fprint(w, `[{"id":"a"}]`)
		case "GET /api/audit":
			if r.URL.Query().Get("before") != "42" || r.URL.Query().Get("q") != "a+b & c" {
				t.Error("bad audit query", r.URL)
			}
			fmt.Fprint(w, `[]`)
		default:
			t.Error("unexpected request", r.URL)
		}
	}))
	defer s.Close()
	t.Setenv("NEBULA_SERVER", s.URL)
	digest := strings.Repeat("ab", 32)
	for _, tt := range []struct{ args, input, body string }{
		{"user create alice", "local-password\n", `{"op":"create","name":"user:alice","password":"local-password"}`},
		{"user password user:alice", "new-password", `{"op":"password","name":"user:alice","password":"new-password"}`},
		{"user create --issuer https://issuer alice --subject id", "", `{"op":"create","name":"user:alice","issuer":"https://issuer","subject":"id"}`},
		{"service-account create ci", "", `{"op":"create","name":"service:ci"}`},
		{"team --server " + s.URL + " create eng", "", `{"op":"team","name":"team:eng"}`},
		{"team add eng alice", "", `{"op":"add","team":"team:eng","name":"user:alice"}`},
		{"team remove team:eng service:ci", "", `{"op":"remove","team":"team:eng","name":"service:ci"}`},
		{"grant team:eng use pool:gpu", "", `{"op":"grant","subject":"team:eng","role":"use","scope":"pool:gpu"}`},
		{"revoke alice runner backend/build", "", `{"op":"revoke","subject":"user:alice","role":"runner","scope":"backend/build"}`},
		{"token issue --ttl 3h service:ci --label=release", "", `{"op":"issue","name":"service:ci","ttl":"3h","label":"release"}`},
		{"token issue", "", `{"op":"issue","ttl":"720h"}`},
		{"token revoke a", "", `{"op":"revoke-token","id":"a"}`},
		{"access set backend/build --pools gpu,cpu --agents gpu-01 --run-as ci --revision " + digest, "",
			`{"op":"boundary","scope":"backend/build","pools":["gpu","cpu"],"agents":["gpu-01"],"runAs":"service:ci","revision":"` + digest + `"}`},
		{"access clear backend", "", `{"op":"clear-boundary","scope":"backend"}`},
	} {
		got := runAccessCLI(t, tt.input, true, strings.Fields(tt.args)...)
		var want map[string]any
		if err := json.Unmarshal([]byte(tt.body), &want); err != nil || !reflect.DeepEqual(<-changes, want) {
			t.Errorf("%s: wrong mutation", tt.args)
		}
		if want["op"] == "issue" && !strings.Contains(got, "one-time") {
			t.Error("issued secret not returned")
		}
	}
	if got := runAccessCLI(t, "", true, "user", "list"); !strings.Contains(got, "alice") || strings.Contains(got, "service:") {
		t.Error(got)
	}
	runAccessCLI(t, "", true, "token", "list")
	runAccessCLI(t, "", true, "audit", "--q", "a+b & c", "--before=42")
	for _, args := range []string{
		"login " + s.URL + " secret", "login " + s.URL + " --token secret", "user create alice secret",
		"user create alice --issuer https://issuer", "token issue --ttl -1h", "access set backend/build --run-as ci",
		"access set backend --pools gpu,", "access set backend/build --run-as ci --revision latest",
	} {
		runAccessCLI(t, "", false, strings.Fields(args)...)
	}
}
