package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"nebula/internal/fleet"
	"nebula/internal/history"
)

func TestExplicitExecutionTargets(t *testing.T) {
	t.Chdir(t.TempDir())
	server := mockFleetCLI(t) // A default server alone must leave local commands local.
	devWrite(t, "job.ts", `export default () => 42`)
	for _, args := range [][]string{
		{"run", "job.ts", "--server", server},
		{"run", "--server=", "job.ts", "--db", "new.db", "--id", "r"},
		{"resume", "job.ts", "--db", "new.db", "--id", "r", "--server", server},
		{"inspect", "--server", server, "--db", "new.db", "--id", "r"},
		{"rerun", "r", "--db", "new.db", "--server", server},
	} {
		var out bytes.Buffer
		err := run(t.Context(), args, &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--server requires --remote") || out.Len() != 0 {
			t.Errorf("%v: %v, output %q", args, err, out.String())
		}
	}
	if _, err := os.Stat("new.db"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected local history: %v", err)
	}
	for _, cmd := range []string{"run", "resume"} {
		var out bytes.Buffer
		err := run(t.Context(), []string{cmd, "job.ts", "--db", "new.db", "--id", "r"}, &out, io.Discard)
		if err != nil || out.String() != "42\n" {
			t.Fatalf("%s: %v, output %q", cmd, err, out.String())
		}
	}
}

func TestClusterArguments(t *testing.T) {
	mockFleetCLI(t) // Fail on any request to the default server.
	selected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/cluster" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		json.NewEncoder(w).Encode(r.URL.Query().Get("run"))
	}))
	defer selected.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"cluster", "r +&", "--server", selected.URL}, "r +&"},
		{[]string{"cluster", "--server=" + selected.URL, "r +&"}, "r +&"},
		{[]string{"cluster", "--server", selected.URL}, ""},
	} {
		var out bytes.Buffer
		var got string
		if err := run(t.Context(), tc.args, &out, io.Discard); err != nil || json.Unmarshal(out.Bytes(), &got) != nil || got != tc.want {
			t.Errorf("%v: %v, output %q", tc.args, err, out.String())
		}
	}
	for _, extra := range []string{"other", "--bogus", "--help"} {
		err := run(t.Context(), []string{"cluster", "r", extra}, io.Discard, io.Discard)
		if err == nil || errors.Is(err, flag.ErrHelp) != (extra == "--help") {
			t.Errorf("cluster r %s: %v", extra, err)
		}
	}
}

func TestHistoryConsumersRequireExistingFile(t *testing.T) {
	t.Chdir(t.TempDir())
	mockFleetCLI(t)
	for _, args := range [][]string{
		{"insights", "--db", "missing.db"},
		{"compare", "--db", "missing.db", "r", "s"},
		{"inspect", "--db", "missing.db", "--id", "r"},
		{"resume", "job.ts", "--db", "missing.db", "--id", "r"},
		{"rerun", "r", "--db", "missing.db", "--dry-run"},
		{"signal", "--db", "missing.db", "--id", "m", "--key", "k", "r", "event"},
	} {
		var out bytes.Buffer
		err := run(t.Context(), args, &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "missing.db") || out.Len() != 0 {
			t.Errorf("%v: %v, output %q", args, err, out.String())
		}
		if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
			t.Fatalf("%v left files %v: %v", args, files, err)
		}
	}
	store, err := history.Open(t.Context(), "empty.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"insights", "--db", "empty.db"}, io.Discard, io.Discard); err != nil {
		t.Fatalf("valid empty history: %v", err)
	}
}

func TestDrainSingleAgentReceipt(t *testing.T) {
	for _, cmd := range []string{"drain", "undrain"} {
		control := fleetExchange{"POST /api/control", change{Action: cmd, ID: "a"}, true}
		sel := fleet.Selector{Pool: "ci"}
		mockFleetCLI(t, control, control, fleetExchange{"POST /api/fleet", fleet.Action{Action: cmd, Selector: sel},
			json.RawMessage(`{"agents":[{"id":"a","pool":"ci"}]}`)})
		for _, extra := range [][]string{nil, {"--json"}} {
			if out, _ := runFleetCLI(t, append([]string{cmd, "a"}, extra...)...); out != "true\n" {
				t.Errorf("%s %v receipt: %q", cmd, extra, out)
			}
		}
		if out, _ := runFleetCLI(t, cmd, "--pool", "ci", "--json"); !strings.Contains(out, `"agents"`) {
			t.Errorf("%s fleet view: %q", cmd, out)
		}
	}
}
