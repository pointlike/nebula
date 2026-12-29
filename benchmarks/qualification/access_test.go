package qualification

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReleaseAccess(t *testing.T) {
	binary := candidate(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()

	root, password, canary := rand.Text(), rand.Text(), rand.Text()
	private := []string{root, password, canary, base64.StdEncoding.EncodeToString([]byte(canary))}
	check := func(where, data string) {
		t.Helper()
		for _, value := range private {
			if strings.Contains(data, value) {
				t.Fatalf("fixture secret appeared in %s", where)
			}
		}
	}
	base := accessCoordinator(t, ctx, binary, root, canary, check)
	client := &http.Client{
		Transport:     &http.Transport{}, // no environment proxy
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()

	// Keep browser and bearer credentials separate. Never print headers, bodies
	// or command output, including on failure.
	as := func(token string) func(string, string, int) string {
		var session *http.Cookie
		return func(path, body string, want int) string {
			t.Helper()
			method := "GET"
			if body != "" {
				method = "POST"
			}
			req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
			if err != nil {
				t.Fatal("invalid fixture request")
			}
			req.Header.Set("X-Nebula-Action", "schedule")
			req.Header.Set("Content-Type", "application/json")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			} else if session != nil {
				req.AddCookie(session)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: request failed", method, req.URL.Path)
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != want {
				t.Fatalf("%s %s: got %d (read error: %t), want %d", method, req.URL.Path, resp.StatusCode, err != nil, want)
			}
			if path == "/auth/login" {
				cookies := resp.Cookies()
				if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Value == "" {
					t.Fatal("missing protected browser session")
				}
				session = cookies[0]
				private = append(private, session.Value)
			}
			result := string(data)
			check(req.URL.Path, result)
			return result
		}
	}
	admin, browser := as(root), as("")
	edit := func(body string) string { t.Helper(); return admin("/api/access", body, 200) }
	edit(fmt.Sprintf(`{"op":"create","name":"user:reader","password":%q}`, password))
	edit(`{"op":"grant","subject":"user:reader","role":"viewer","scope":"reports"}`)
	edit(`{"op":"create","name":"service:builder"}`)
	edit(`{"op":"grant","subject":"service:builder","role":"runner","scope":"builds/job"}`)
	edit(`{"op":"grant","subject":"service:builder","role":"use","scope":"agent:local"}`)
	var issued struct {
		Token  struct{ ID string }
		Secret string
	}
	reply := edit(`{"op":"issue","name":"service:builder","ttl":"1h"}`)
	if json.Unmarshal([]byte(reply), &issued) != nil || issued.Token.ID == "" || issued.Secret == "" {
		t.Fatal("missing service credential")
	}
	private = append(private, issued.Secret)
	service := as(issued.Secret)

	publish := func(project, code string) {
		t.Helper()
		admin("/api/publish", fmt.Sprintf(`{"name":%q,"pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, project, code), 200)
	}
	publish("reports", `import {pipeline, step, secret, extension} from "@nebula/sdk"
import {snapshot} from "@nebula/sdk/build"
const read = extension("fixture.read", {
  input: v => v, output: v => v, secretFiles: { SAMPLE: secret("sample") }
})
export default pipeline("report", async () => {
  await snapshot(".")
  await step("log")("report-log")
  return read("report")
})`)
	publish("builds", `import {pipeline, step} from "@nebula/sdk"
export default pipeline("build", async () => step("log")("build-log"))`)
	const reports, builds = "/api/pipelines/reports/job", "/api/pipelines/builds/job"
	admin(reports+"/run", `{"id":"report-run","previews":true}`, 202)
	service(reports+"/run", `{}`, 404)
	var build struct{ ID string }
	if json.Unmarshal([]byte(service(builds+"/run", `{}`, 202)), &build) != nil || build.ID == "" {
		t.Fatal("missing service run ID")
	}
	for _, id := range []string{"report-run", build.ID} {
		for {
			var page struct{ Runs []struct{ ID, Status string } }
			if json.Unmarshal([]byte(admin("/api/runs?id="+id, "", 200)), &page) != nil {
				t.Fatal("invalid run list")
			}
			if len(page.Runs) == 1 && page.Runs[0].ID == id && page.Runs[0].Status == "passed" {
				break
			}
			if ctx.Err() != nil || len(page.Runs) == 1 && page.Runs[0].Status == "failed" {
				t.Fatal("fixture pipeline did not pass")
			}
			time.Sleep(15 * time.Millisecond)
		}
	}

	if !strings.Contains(browser("/", "", 200), `<div id="app">`) {
		t.Fatal("missing dashboard shell")
	}
	browser("/api/overview", "", 401)
	browser("/auth/login", fmt.Sprintf(`{"name":"reader","password":%q}`, password), 200)
	if !strings.Contains(browser("/api/me", "", 200), `"name":"user:reader"`) {
		t.Fatal("wrong dashboard identity")
	}
	browser("/api/access", "", 404)
	browser(reports, "", 200)
	browser(reports+"/run", `{}`, 403)
	browser(builds, "", 404)
	buildDetail := "/api/run?id=" + build.ID
	browser(buildDetail, "", 404)
	if !strings.Contains(service(buildDetail, "", 200), `"actor":"service:builder"`) {
		t.Fatal("wrong service run attribution")
	}
	for _, path := range []string{"/api/pipelines", "/api/overview", "/api/runs"} {
		all, scoped, automation := admin(path, "", 200), browser(path, "", 200), service(path, "", 200)
		if !strings.Contains(all, "reports") || !strings.Contains(all, "builds") ||
			!strings.Contains(scoped, "reports") || strings.Contains(scoped, "builds") || strings.Contains(scoped, build.ID) ||
			!strings.Contains(automation, "builds") || strings.Contains(automation, "reports") || strings.Contains(automation, "report-run") {
			t.Fatalf("wrong project visibility in %s", path)
		}
	}

	const logs, files = "/api/logs?id=report-run", "/api/run-artifact?id=report-run"
	var refs []struct{ Digest string }
	if json.Unmarshal([]byte(admin(files, "", 200)), &refs) != nil || len(refs) != 1 || refs[0].Digest == "" {
		t.Fatal("missing snapshot")
	}
	download := files + "&digest=" + refs[0].Digest
	checkDetail := func(logs, artifacts, previews bool) {
		t.Helper()
		d := browser("/api/run?id=report-run", "", 200)
		var grants struct{ CanReadLogs, CanReadArtifacts, CanReadPreviews bool }
		if json.Unmarshal([]byte(d), &grants) != nil || grants.CanReadLogs != logs ||
			grants.CanReadArtifacts != artifacts || grants.CanReadPreviews != previews ||
			strings.Contains(d, "report-preview") != previews ||
			!previews && (strings.Contains(d, "report-log") || strings.Contains(d, refs[0].Digest)) {
			t.Fatal("wrong run permissions or preview visibility")
		}
	}
	checkDetail(false, false, false)
	browser(logs, "", 403)
	browser(files, "", 404)
	browser(download, "", 404)
	edit(`{"op":"grant","subject":"user:reader","role":"logs","scope":"reports/job"}`)
	checkDetail(true, false, false)
	if !strings.Contains(browser(logs, "", 200), "report-log") {
		t.Fatal("missing authorized log")
	}
	browser(files, "", 404)
	edit(`{"op":"grant","subject":"user:reader","role":"artifacts","scope":"reports/job"}`)
	checkDetail(true, true, false)
	if !strings.Contains(browser(files, "", 200), refs[0].Digest) || !strings.Contains(browser(download, "", 200), "report-artifact") {
		t.Fatal("missing authorized snapshot")
	}
	edit(`{"op":"grant","subject":"user:reader","role":"previews","scope":"reports/job"}`)
	checkDetail(true, true, true)

	edit(`{"op":"revoke","subject":"service:builder","role":"runner","scope":"builds/job"}`)
	service(buildDetail, "", 404)
	service("/api/me", "", 200)
	start := time.Now()
	edit(fmt.Sprintf(`{"op":"revoke-token","id":%q}`, issued.Token.ID))
	service("/api/me", "", 401)
	t.Logf("metric access_token_revoke_and_check_us=%v", time.Since(start).Microseconds())
	browser("/auth/logout", `{}`, 200)
	browser("/api/me", "", 401)
	admin("/api/access", "", 200)
	if !strings.Contains(admin("/api/audit", "", 200), build.ID) {
		t.Fatal("missing service launch audit")
	}
}

func accessCoordinator(t *testing.T, ctx context.Context, binary, root, canary string, check func(string, string)) string {
	t.Helper()
	dir, source, bundle := t.TempDir(), t.TempDir(), t.TempDir()
	// A bound handler's stderr is suppressed. Only its harmless result should
	// reach previews. The snapshot can only include the separate source tree.
	for path, content := range map[string]string{
		filepath.Join(source, "note"):           "report-artifact",
		filepath.Join(dir, "bindings.json"):     `{"secrets":{"sample":{"env":"FIXTURE_SAMPLE"}}}`,
		filepath.Join(bundle, "extension.json"): `{"name":"fixture","version":"1.0.0","protocol":1,"handlers":{"fixture.read":{"command":["sh","read.sh"]}}}`,
		filepath.Join(bundle, "read.sh"): `set -eu
test -s "$SAMPLE"
cat "$SAMPLE" >&2
echo '"report-preview"'
`,
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(ctx, binary, "serve", "--listen", "127.0.0.1:0", "--db", "runs.db", "--shutdown-grace", "0",
		"--artifacts", "objects", "--allow-read", source, "--extension", bundle, "--bindings", "bindings.json")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "NEBULA_TOKEN=" + root, "FIXTURE_SAMPLE=" + canary}
	value := startPeer(t, ctx, cmd, "Nebula coordinator: http://127.0.0.1:", check)
	if port, err := strconv.ParseUint(value, 10, 16); err == nil && port > 0 {
		return fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	t.Fatal("coordinator did not announce a loopback port")
	return ""
}
