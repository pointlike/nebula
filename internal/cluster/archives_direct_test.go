package cluster

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/scheduler"
)

// Marks requests made via the agent's coordinator-only transport (in
// production this may include a client certificate).
type controlTransport struct{}

func (controlTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("X-Test-Client", "agent")
	return http.DefaultTransport.RoundTrip(req)
}

func TestDirectAttemptArchives(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	worker := archiveStore(t, t.TempDir())
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "out"), []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	ref, err := worker.Snapshot(ctx, src, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	f, err := worker.Archive(ref.Digest)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}

	h := NewHub(nil, nil, nil)
	id, key := token(), token()
	offerForAttempt := func() *offer { return &offer{started: true, archives: archiveGrant{input: ref.Digest, upload: true}} }
	p := &peer{registered: true, pending: map[string]*offer{id: offerForAttempt()}}
	h.peers["builder"] = p
	const root = "/test-bucket/ci/"
	final := root + "sha256/" + strings.TrimPrefix(ref.Digest, "sha256:") + ".tar"
	var parts, copies, downloads, aborts, cleaned atomic.Int32
	var redirect atomic.Bool
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Client") != "" || r.Header.Get(agentHeader) != "" || r.Header.Get(attemptHeader) != "" || strings.Contains(r.RequestURI, id) || strings.Contains(r.RequestURI, key) {
			t.Error("leaked coordinator credentials or client transport to storage")
		}
		q := r.URL.Query()
		stage := strings.HasPrefix(r.URL.Path, root+"staging/")
		if !stage && r.URL.Path != final {
			t.Error("wrong storage scope")
			w.WriteHeader(403)
			return
		}
		if q.Has("X-Amz-Signature") {
			if r.Header.Get("Authorization") != "" || q.Get("X-Amz-Expires") == "" || strings.Contains(r.RequestURI, "never-send-secret") {
				t.Error("unsafe storage grant")
			}
			switch {
			case r.Method == "GET" && !stage:
				downloads.Add(1)
				w.Write(data)
			case r.Method == "PUT" && stage && q.Get("partNumber") == "1" && q.Has("uploadId"):
				if r.ContentLength != ref.Size || q.Get("X-Amz-SignedHeaders") != "content-length;host" {
					t.Error("unbound part length")
				}
				if redirect.Load() {
					w.Header().Set("Location", "/capture")
					w.WriteHeader(307)
					return
				}
				if parts.Add(1) == 1 {
					w.WriteHeader(503)
					return
				}
				b, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(b, data) {
					t.Error("wrong part data")
				}
				w.Header().Set("ETag", `"part"`)
			default:
				t.Error("agent got access outside its grant")
				w.WriteHeader(403)
			}
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Error("missing coordinator signature")
		}
		switch {
		case r.Method == "POST" && q.Has("uploads"):
			fmt.Fprint(w, `<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == "POST" && q.Has("uploadId"):
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("unconditional publication")
			}
			fmt.Fprint(w, `<CompleteMultipartUploadResult><ETag>"object"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == "GET" && stage:
			w.Header().Set("ETag", `"object"`)
			w.Write(data)
		case r.Method == "PUT" && !stage && strings.HasPrefix(r.Header.Get("X-Amz-Copy-Source"), root+"staging/"):
			copies.Add(1)
			fmt.Fprint(w, `<CopyPartResult><ETag>"copy"</ETag></CopyPartResult>`)
		case r.Method == "DELETE" && stage:
			if q.Has("uploadId") {
				aborts.Add(1)
			} else {
				cleaned.Add(1)
			}
			w.WriteHeader(204)
		default:
			t.Error("unexpected storage request")
			w.WriteHeader(400)
		}
	}))
	defer storage.Close()
	objects, err := artifact.OpenS3(t.TempDir(), artifact.S3Config{Endpoint: storage.URL, Bucket: "test-bucket", Prefix: "ci", AccessKey: "coordinator", SecretKey: "never-send-secret"})
	if err != nil {
		t.Fatal(err)
	}
	archives := h.Archives(objects)
	var commits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/artifacts/{digest}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Client") != "agent" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get(attemptHeader) != id {
			t.Error("missing coordinator identity")
		}
		if r.ContentLength > 128 || r.ContentLength < 0 {
			t.Error("archive relayed through coordinator")
		}
		if r.Header.Get(transferHeader) == "commit" {
			switch commits.Add(1) {
			case 1:
				// Leader loss after the last part. The new hub owns the
				// attempt but has no in-memory multipart session.
				h.mu.Lock()
				old := p.pending[id].archives.output
				p.pending[id] = offerForAttempt()
				h.mu.Unlock()
				old.abort()
			case 2:
				// Publication committed but the acknowledgement got lost.
				rec := httptest.NewRecorder()
				archives(rec, r)
				if rec.Code != 204 {
					t.Errorf("commit: %d", rec.Code)
				}
				w.WriteHeader(503)
				return
			}
		}
		archives(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	a := Agent{Info: scheduler.Agent{ID: "builder"}, Key: key, Server: server.URL, Store: worker, Client: &http.Client{Transport: controlTransport{}}}
	if err := a.transfer(ctx, id, ref, true); err != nil {
		t.Fatal(err)
	}
	if commits.Load() != 2 || parts.Load() != 3 || copies.Load() != 1 || cleaned.Load() != 1 {
		t.Fatalf("commits=%d parts=%d copies=%d cleanups=%d", commits.Load(), parts.Load(), copies.Load(), cleaned.Load())
	}
	a.Store = archiveStore(t, t.TempDir())
	if err := a.transfer(ctx, id, ref, false); err != nil {
		t.Fatal(err)
	}
	if downloads.Load() != 1 || a.Store.Verify(ctx, ref) != nil {
		t.Fatal("missing verified direct input")
	}
	other := ref
	other.Digest = "sha256:" + strings.Repeat("0", 64)
	if err := (archiveTransfer{&a, id, other}).once(ctx, true); err == nil {
		t.Fatal("reserved a second output")
	}
	if err := (archiveTransfer{&a, id, other}).once(ctx, false); err == nil {
		t.Fatal("granted unrelated input")
	}

	h.mu.Lock()
	p.pending[id] = offerForAttempt()
	h.mu.Unlock()
	redirect.Store(true)
	err = a.transfer(ctx, id, ref, true)
	if err == nil || strings.Contains(err.Error(), "Signature") || strings.Contains(err.Error(), id) || aborts.Load() != 2 {
		t.Fatalf("storage redirect was not privately aborted: aborts=%d", aborts.Load())
	}
}
