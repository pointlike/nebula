package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func testS3(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	endpoint := httptest.NewServer(handler)
	t.Cleanup(endpoint.Close)
	s, err := OpenS3(t.TempDir(), S3Config{Endpoint: endpoint.URL, Bucket: "test-bucket", Prefix: "ci/run", AccessKey: "key", SecretKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestS3RejectsUnsafeConfig(t *testing.T) {
	cfg := S3Config{Endpoint: "https://s3.example.test", Bucket: "test-bucket", AccessKey: "key", SecretKey: "secret"}
	for _, endpoint := range []string{"http://s3.example.test", "https://secret@host", "https://host/bucket", "https://host/?auth=secret", "https://host#secret"} {
		bad := cfg
		bad.Endpoint = endpoint
		if _, err := OpenS3(t.TempDir(), bad); err == nil || strings.Contains(err.Error(), "secret") {
			t.Error("unsafe endpoint accepted or disclosed")
		}
	}
	for _, p := range []string{"/", "foo/../bar", "/abs", "./a", "a//b", "a%2fb"} {
		bad := cfg
		bad.Prefix = p
		if _, err := OpenS3(t.TempDir(), bad); err == nil {
			t.Errorf("unsafe prefix %q", p)
		}
	}
}

func TestS3RemoteAuthority(t *testing.T) {
	ctx := t.Context()
	var data atomic.Value
	data.Store("")
	var writes atomic.Int32
	s := testS3(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Error("missing coordinator signature")
		}
		if r.Method == "PUT" {
			writes.Add(1)
			v, _ := io.ReadAll(r.Body)
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Content-Sha256") != hashHex(v) {
				t.Error("unconditional or unverified write")
			}
			data.Store(string(v))
			w.Header().Set("ETag", `"v1"`)
			return
		}
		switch value := data.Load().(string); value {
		case "":
			http.NotFound(w, r)
		case "good":
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(304)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			io.WriteString(w, value)
		default:
			w.Header().Set("ETag", `"v2"`)
			io.WriteString(w, value)
		}
	})
	ref := Ref{"tree", "sha256:" + hashHex([]byte("good")), 4}
	receive := func() error { return s.Receive(ctx, ref, strings.NewReader("good")) }
	if err := receive(); err != nil {
		t.Fatal(err)
	}
	f, err := s.ArchiveContext(ctx, ref.Digest)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := receive(); err != nil {
		t.Fatal(err)
	}
	if uploaded, downloaded, failed := s.TransferStats(); uploaded != 4 || downloaded != 0 || failed != 0 {
		t.Fatalf("warm cache stats %d/%d/%d", uploaded, downloaded, failed)
	}
	if err := os.WriteFile(f.Name(), []byte("oops"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err = s.ArchiveContext(ctx, ref.Digest)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "good" {
		t.Fatal("corrupt local cache not repaired")
	}
	data.Store("evil")
	if err := s.Verify(ctx, ref); !errors.Is(err, errCorrupt) {
		t.Fatalf("verify: %v", err)
	}
	if _, err := s.ArchiveContext(ctx, ref.Digest); !errors.Is(err, errCorrupt) {
		t.Fatalf("stale cache: %v", err)
	}
	if err := receive(); !errors.Is(err, errCorrupt) || writes.Load() != 1 {
		t.Fatalf("overwrote a corrupt immutable key: %v", err)
	}
	data.Store("")
	if _, err := s.ArchiveContext(ctx, ref.Digest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("served deleted object: %v", err)
	}
}

func TestS3PublicationRace(t *testing.T) {
	for _, winner := range []string{"same", "evil"} {
		t.Run(winner, func(t *testing.T) {
			var written atomic.Bool
			s := testS3(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "PUT" {
					written.Store(true)
					w.WriteHeader(412)
					return
				}
				if !written.Load() {
					http.NotFound(w, r)
					return
				}
				io.WriteString(w, winner)
			})
			ref := Ref{"tree", "sha256:" + hashHex([]byte("same")), 4}
			err := s.Receive(t.Context(), ref, strings.NewReader("same"))
			if (err == nil) != (winner == "same") {
				t.Fatalf("competing value %q: %v", winner, err)
			}
		})
	}
}

func TestS3StagingFaults(t *testing.T) {
	const initiate = `<InitiateMultipartUploadResult><UploadId>id/+=</UploadId></InitiateMultipartUploadResult>`
	const complete = `<CompleteMultipartUploadResult><ETag>"tag"</ETag></CompleteMultipartUploadResult>`
	for _, fault := range []string{"cancel", "stage", "size", "digest", "etag", "copy", "complete"} {
		t.Run(fault, func(t *testing.T) {
			var aborted, deleted, copies atomic.Int32
			s := testS3(t, func(w http.ResponseWriter, r *http.Request) {
				stage := strings.Contains(r.URL.Path, "/staging/")
				q := r.URL.Query()
				switch {
				case r.Method == "DELETE":
					if q.Get("uploadId") == "id/+=" {
						aborted.Add(1)
					} else if stage {
						deleted.Add(1)
					} else {
						t.Error("deleted CAS key")
					}
					w.WriteHeader(204)
				case r.Method == "POST" && q.Has("uploads"):
					io.WriteString(w, initiate)
				case r.Method == "POST":
					if q.Get("uploadId") != "id/+=" || r.Header.Get("If-None-Match") != "*" {
						t.Error("unsafe completion")
					}
					if stage && fault == "stage" || !stage && fault == "complete" {
						io.WriteString(w, ` <Error><Code>InternalError</Code></Error>`)
						return
					}
					if !stage {
						t.Error("published after a fault")
					}
					io.WriteString(w, complete)
				case r.Method == "GET" && stage:
					if fault != "etag" {
						w.Header().Set("ETag", `"staged"`)
					}
					switch fault {
					case "size":
						io.WriteString(w, "good+")
					case "digest":
						io.WriteString(w, "evil")
					default:
						io.WriteString(w, "good")
					}
				case r.Method == "PUT" && !stage:
					if r.Header.Get("X-Amz-Copy-Source-If-Match") != `"staged"` {
						t.Error("copy did not pin the verified version")
					}
					copies.Add(1)
					if fault == "copy" {
						io.WriteString(w, `<Error><Code>InternalError</Code></Error>`)
						return
					}
					io.WriteString(w, `<CopyPartResult><ETag>tag</ETag></CopyPartResult>`)
				default:
					t.Error("unexpected operation")
					w.WriteHeader(400)
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ref := Ref{"tree", "sha256:" + hashHex([]byte("good")), 4}
			u, targets, err := s.BeginUpload(ctx, ref)
			if err != nil || len(targets) != 1 {
				t.Fatalf("begin: %v", err)
			}
			if fault == "cancel" {
				cancel()
			}
			if err := u.Commit(ctx, []string{`"tag"`}); err == nil {
				t.Fatal("accepted failed upload")
			}
			if deleted.Load() != 1 {
				t.Error("missing staging cleanup")
			}
			if fault == "digest" || fault == "size" || fault == "etag" {
				if copies.Load() != 0 {
					t.Fatal("copied unverified bytes")
				}
			} else if aborted.Load() != 1 {
				t.Error("missing multipart abort")
			}
			if up, _, fail := s.TransferStats(); up != 0 || fail != 1 {
				t.Fatalf("stats %d/%d", up, fail)
			}
		})
	}
}

func TestS3RejectsOccupiedPrefix(t *testing.T) {
	s := testS3(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/.nebula-owner"):
			http.NotFound(w, r)
		case r.Method == "GET" && r.URL.Query().Get("prefix") == "ci/run/":
			fmt.Fprint(w, `<ListBucketResult><Contents><Key>ci/run/unrelated</Key></Contents></ListBucketResult>`)
		default:
			t.Errorf("unexpected request to occupied prefix: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	})
	if err := s.BindRemote(t.Context(), strings.Repeat("a", 32), true); err == nil || !strings.Contains(err.Error(), "nonempty") {
		t.Fatal("expected occupied prefix error, got", err)
	}
}

func TestS3GCOnlyVisitsCanonicalObjects(t *testing.T) {
	const prefix = "ci/run/sha256/"
	sum := strings.Repeat("a", 64)
	var pages, removes atomic.Int32
	s := testS3(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			if r.URL.Path != "/test-bucket/"+prefix+sum+".tar" || r.Header.Get("If-Match") != `"version"` {
				t.Error("unsafe deletion")
			}
			removes.Add(1)
			w.WriteHeader(204)
			return
		}
		q := r.URL.Query()
		if q.Get("prefix") != prefix || q.Get("list-type") != "2" {
			t.Error("wrong list scope")
		}
		io.WriteString(w, `<ListBucketResult>`)
		if pages.Add(1) == 1 {
			for _, k := range []string{sum + ".tar", prefix + "../" + sum + ".tar", prefix + strings.ToUpper(sum) + ".tar", "ci/run/staging/" + sum} {
				fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", k)
			}
			io.WriteString(w, `<IsTruncated>true</IsTruncated><NextContinuationToken>token+/=</NextContinuationToken>`)
		} else {
			if q.Get("continuation-token") != "token+/=" {
				t.Error("missing continuation")
			}
			fmt.Fprintf(w, `<Contents><Key>%s%s.tar</Key><LastModified>2026-01-01T00:00:00Z</LastModified><ETag>"version"</ETag><Size>4</Size></Contents>`, prefix, sum)
		}
		io.WriteString(w, `</ListBucketResult>`)
	})
	var items []RemoteObject
	err := s.WalkRemote(t.Context(), func(o RemoteObject) error { items = append(items, o); return nil })
	if err != nil || len(items) != 1 || items[0].Digest != "sha256:"+sum {
		t.Fatalf("objects %v: %v", items, err)
	}
	if err := s.DeleteRemote(t.Context(), items[0]); err != nil {
		t.Fatal(err)
	}
	items[0].ETag = "*"
	if err := s.DeleteRemote(t.Context(), items[0]); err == nil || removes.Load() != 1 {
		t.Fatal("unconditional GC")
	}
}
