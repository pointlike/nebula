package maintenance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"nebula/internal/artifact"
	"nebula/internal/cluster"
	"nebula/internal/pgtest"
	"nebula/internal/postgres"
)

func TestPostgresVolumeIdentity(t *testing.T) {
	ctx := t.Context()
	_, _, path := historyAt(t, pgtest.Path(t))
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, first, second, ""} {
		if err := RegisterStore(ctx, path, dir, false); err != nil {
			t.Fatal(err)
		}
		if err := RegisterArchive(ctx, path, dir, nil); (err == nil) != (dir == first) {
			t.Fatal("wrong volume decision", dir, err)
		}
	}
}

func TestPostgresRemoteVerification(t *testing.T) {
	ctx := t.Context()
	_, db, path := historyAt(t, pgtest.Path(t))
	var owner string
	if err := db.QueryRowContext(ctx, `SELECT id FROM storage_identity`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("good")))
	historySQL(t, db, `INSERT INTO run_exports VALUES ('job',?,4)`, "sha256:"+digest)
	var content atomic.Value
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := content.Load().(string)
		switch {
		case strings.HasSuffix(r.URL.Path, "/.nebula-owner"):
			fmt.Fprint(w, owner)
		case r.URL.Query().Get("list-type") == "2":
			fmt.Fprint(w, "<ListBucketResult>")
			if data != "" {
				fmt.Fprintf(w, `<Contents><Key>sha256/%s.tar</Key><Size>4</Size><ETag>"etag"</ETag><LastModified>2020-01-01T00:00:00Z</LastModified></Contents>`, digest)
			}
			fmt.Fprint(w, "</ListBucketResult>")
		case r.URL.Path == "/test/sha256/"+digest+".tar" && data != "":
			w.Header().Set("ETag", `"etag"`)
			fmt.Fprint(w, data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer endpoint.Close()
	store, err := artifact.OpenS3(t.TempDir(), artifact.S3Config{Endpoint: endpoint.URL, Bucket: "test", AccessKey: "test", SecretKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterArchive(ctx, path, "", store); err != nil {
		t.Fatal(err)
	}
	s := Service{Path: path, Remote: store}
	// A prior valid read and an unchanged ETag must not mask corruption.
	for _, data := range []string{"good", "evil", ""} {
		content.Store(data)
		err := s.VerifyRemote(ctx)
		if (err == nil) != (data == "good") || err != nil && !strings.Contains(err.Error(), digest) {
			t.Fatalf("verify %q: %v", data, err)
		}
	}
}

func TestPostgresRemoteSweep(t *testing.T) {
	ctx := t.Context()
	dsn := pgtest.DSN(t)
	c, err := postgres.Open(ctx, dsn, "collector")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	lease, err := c.Acquire(ctx)
	if err != nil || lease == nil {
		t.Fatal("collector was not elected", err)
	}
	_, db, path := historyAt(t, lease.Path)
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	var owner string
	if err := db.QueryRowContext(ctx, `SELECT id FROM storage_identity`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	keep, queued, orphan := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	historySQL(t, db, `INSERT INTO run_exports VALUES ('job',?,42)`, "sha256:"+keep)
	historySQL(t, db, `INSERT INTO wakeups VALUES ('waiting',1,1,'profile',?)`, []byte(`{"artifact":"sha256:`+queued+`"}`))
	var attempts atomic.Int32
	var wrongOwner atomic.Bool
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/.nebula-owner"):
			if wrongOwner.Load() {
				fmt.Fprint(w, "unrelated")
				return
			}
			fmt.Fprint(w, owner)
		case r.URL.Query().Get("list-type") == "2":
			fmt.Fprint(w, "<ListBucketResult>")
			for _, digest := range []string{keep, queued, orphan} {
				fmt.Fprintf(w, `<Contents><Key>sha256/%s.tar</Key><Size>42</Size><ETag>"etag"</ETag><LastModified>2020-01-01T00:00:00Z</LastModified></Contents>`, digest)
			}
			fmt.Fprint(w, "</ListBucketResult>")
		case r.Method == "DELETE" && r.URL.Path == "/test/sha256/"+orphan+".tar" && r.Header.Get("If-Match") == `"etag"`:
			if attempts.Add(1) > 1 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer endpoint.Close()
	store, err := artifact.OpenS3(t.TempDir(), artifact.S3Config{Endpoint: endpoint.URL, Bucket: "test", AccessKey: "test", SecretKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	s := Service{Path: path, Remote: store, Retention: Settings{UnusedArtifacts: "1d"}}
	if err := RegisterArchive(ctx, path, "", store); err != nil {
		t.Fatal(err)
	}
	wrongOwner.Store(true)
	if _, err := s.Prune(ctx, true); err == nil {
		t.Fatal("accepted a foreign prefix")
	}
	wrongOwner.Store(false)
	historySQL(t, db, `INSERT INTO submissions VALUES ('busy','profile','','normal',1)`)
	if _, err := s.Prune(ctx, true); err == nil {
		t.Fatal("collected with an outstanding command")
	}
	historySQL(t, db, `DELETE FROM submissions`)
	for _, apply := range []bool{false, true} {
		summary, err := s.Prune(ctx, apply)
		if err != nil || len(summary.Files) != 1 || summary.Files[0].Reclaimable != 42 || (attempts.Load() == 1) != apply {
			t.Fatalf("apply=%t: %+v %v", apply, summary, err)
		}
	}
	checkHistoryRows(t, db, "nebula_leader WHERE sweeping", 0)
	if _, err := s.Prune(ctx, true); err == nil || attempts.Load() != 2 {
		t.Fatal("ambiguous deletion succeeded", err)
	}
	if err := lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if next, err := c.Acquire(ctx); !errors.Is(err, postgres.ErrSweepInterrupted) || next != nil {
		t.Fatal("elected a new writer after an interrupted sweep", next, err)
	}
}
