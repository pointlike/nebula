package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nebula/internal/dashboard"
	"nebula/internal/history"
	"nebula/internal/runs"
	"nebula/internal/trigger"
)

func lineageDB(t *testing.T, seed string) (*history.SQLite, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := trigger.Open(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO events VALUES ('root',1,'{"kind":"started","at":1}'),
			('root',2,'{"kind":"waiting","at":2,"invocations":[{"name":"release"}]}');
		`+seed); err != nil {
		t.Fatal(err)
	}
	return store, path
}

func TestInspectLineageTree(t *testing.T) {
	_, path := lineageDB(t, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<101)
		INSERT INTO child_runs(parent,invocation,child,name,input,input_hash)
		SELECT 'root',i*2,'job-'||i,'build','private input','private hash' FROM n;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<15)
		INSERT INTO child_runs(parent,invocation,child,name,input_hash)
		SELECT CASE WHEN i=1 THEN 'job-1' ELSE 'nested-'||(i-1) END,7,'nested-'||i,'test','private hash' FROM n;
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status,run)
		VALUES ('event','private trigger',1,'p','config','rev',1,'run:root','submitted','follow-up');`)
	inspect := func(id string, extra ...string) history.RunLink {
		t.Helper()
		var out bytes.Buffer
		args := []string{"inspect", "--tree", "--db", path, "--id", id}
		if err := run(t.Context(), append(args, extra...), &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var node history.RunLink
		if err := json.Unmarshal(out.Bytes(), &node); err != nil || strings.Contains(out.String(), "private") {
			t.Fatalf("inspect --tree: %s, %v", out.String(), err)
		}
		return node
	}
	root := inspect("root")
	if root.ID != "root" || root.Status != "waiting" || root.Total != 101 || len(root.Children) != 100 || root.Next != 200 ||
		!slices.Equal(root.Related, []history.RelatedRun{{ID: "follow-up", Kind: "triggered"}}) {
		t.Fatalf("unexpected root: %+v", root.Lineage)
	}
	branch := root.Children[0]
	if branch.ID != "job-1" || branch.Invocation != 2 || branch.Parent != nil || branch.Children[0].ID != "nested-1" {
		t.Fatalf("unexpected branch: %+v", branch)
	}
	for branch.Lineage != nil {
		branch = branch.Children[0]
	}
	if !branch.HasChildren || inspect(branch.ID).Parent.Invocation != 7 {
		t.Fatalf("cannot continue a deep tree: %+v", branch)
	}
	tail := inspect("root", "--after", "200")
	if tail.Next != 0 || tail.Total != 101 || len(tail.Children) != 1 || tail.Children[0].ID != "job-101" {
		t.Fatalf("bad cursor: %+v", tail.Lineage)
	}
	if err := run(t.Context(), []string{"inspect", "--tree", "--db", path, "--id", "missing"}, io.Discard, io.Discard); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
}

func TestLineageAccess(t *testing.T) {
	store, path := lineageDB(t, `
		INSERT INTO pipeline_runs VALUES
			('root','p','ci','rev','private'),('one','p','ci','rev','private'),
			('upstream','p','build','rev','private'),('other','p','test','rev','private'),
			('hidden','q','ci','rev','private'),('denied','p','ci','rev','private');
		-- An out-of-scope edge must not affect counts or cursors. The last
		-- request is still in the admission queue without a pipeline_runs row.
		INSERT INTO child_runs(parent,invocation,child,name,input_hash,status,ended) VALUES
			('root',1,'hidden','private','private','failed',3),
			('root',3,'one','first','private','failed',3), ('root',7,'two','second','private','',0);
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status,run,payload) VALUES
			('a','1',1,'p','c','r',1,'run:upstream','submitted','root','private'),
			('b','2',1,'p','c','r',1,'run:root','submitted','other','private'),
			('c','3',1,'p','c','r',1,'run:root','submitted','hidden','private'),
			('d','4',1,'p','c','r',1,'hook:run:root','submitted','private','private'),
			('e','5',1,'p','c','r',1,'run:root','filtered','','private');
		INSERT INTO run_exports VALUES ('root','private digest',42);
		INSERT INTO run_objects VALUES ('other','private digest'), ('one','private digest'), ('hidden','private digest');`)
	h := dashboard.CoordinatorHandler(runs.Service{Store: store}, path, func() uint64 { return 1 }, true, nil)
	allowArtifacts := false
	a := &dashboard.Access{Pipelines: []string{"p/build", "p/ci", "p/test"},
		Check: func(_ context.Context, id string) (dashboard.RunAccess, error) {
			if id == "denied" || id == "hidden" {
				return dashboard.RunAccess{}, runs.ErrNotFound
			}
			return dashboard.RunAccess{CanReadArtifacts: allowArtifacts && id != "other"}, nil
		}}
	get := func(query string, status int) history.Lineage {
		t.Helper()
		req := httptest.NewRequestWithContext(dashboard.WithAccess(t.Context(), a), "GET", "/api/lineage?"+query, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != status || strings.Contains(body, "hidden") || strings.Contains(body, "private") {
			t.Fatalf("%s: %d %s", query, w.Code, body)
		}
		var page history.Lineage
		if status == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.Children == nil {
				t.Fatalf("%s: %s %v", query, body, err)
			}
		}
		return page
	}
	for _, query := range []string{"", "id=root&after=-1", "id=root&after=abc", "id=root&limit=201"} {
		get(query, http.StatusBadRequest)
	}
	get("id=denied", http.StatusNotFound)
	get("id=hidden", http.StatusNotFound)
	get("id=missing", http.StatusNotFound)
	page := get("id=root&limit=1", http.StatusOK)
	if page.Total != 2 || page.Completed != 1 || page.Next != 3 || len(page.Children) != 1 || page.Children[0].ID != "one" ||
		len(page.Related) != 2 || !slices.Contains(page.Related, history.RelatedRun{ID: "upstream", Kind: "triggered-by"}) ||
		!slices.Contains(page.Related, history.RelatedRun{ID: "other", Kind: "triggered"}) {
		t.Fatalf("first page: %+v", page)
	}
	allowArtifacts = true
	page = get("id=root&limit=1&after=3", http.StatusOK)
	if page.Total != 2 || page.Completed != 1 || page.Next != 0 || len(page.Children) != 1 || page.Children[0].ID != "two" ||
		len(page.Related) != 3 || !slices.Contains(page.Related, history.RelatedRun{ID: "one", Kind: "artifact-reference"}) {
		t.Fatalf("next page: %+v", page)
	}
	page = get("id=one", http.StatusOK)
	if page.Parent == nil || page.Parent.ID != "root" || page.Parent.Invocation != 3 || page.Parent.Status != "waiting" {
		t.Fatalf("parent: %+v", page.Parent)
	}
}
