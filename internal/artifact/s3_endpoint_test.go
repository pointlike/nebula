package artifact

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Set NEBULA_TEST_S3_ENDPOINT and NEBULA_TEST_S3_BUCKET to an existing test
// bucket and supply AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, optionally
// AWS_REGION and AWS_SESSION_TOKEN. Never share a prefix between test runs.
func TestS3Endpoint(t *testing.T) {
	endpoint := os.Getenv("NEBULA_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set NEBULA_TEST_S3_ENDPOINT to run")
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	cfg := S3Config{
		Endpoint: endpoint, Region: os.Getenv("AWS_REGION"), Bucket: os.Getenv("NEBULA_TEST_S3_BUCKET"),
		Prefix:    fmt.Sprintf("nebula-tests/%x", nonce),
		AccessKey: os.Getenv("AWS_ACCESS_KEY_ID"), SecretKey: os.Getenv("AWS_SECRET_ACCESS_KEY"), SessionToken: os.Getenv("AWS_SESSION_TOKEN"),
	}
	open := func(t *testing.T) *Store {
		t.Helper()
		s, err := OpenS3(t.TempDir(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	server := open(t)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var items []RemoteObject
		if err := server.WalkRemote(ctx, func(obj RemoteObject) error { items = append(items, obj); return nil }); err != nil {
			t.Error(err)
		}
		for _, obj := range items {
			if err := server.DeleteRemote(ctx, obj); err != nil {
				t.Error(err)
			}
		}
	}()
	for _, size := range []int64{64, partSize + 1024} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			ctx := t.Context()
			agent, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			src := t.TempDir()
			f, err := os.Create(filepath.Join(src, "data"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte("end"), size-3); err != nil {
				t.Fatal(err)
			}
			f.Close()
			ref, err := agent.Snapshot(ctx, src, []string{"."})
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			u, targets, err := server.BeginUpload(ctx, ref)
			if err != nil {
				t.Fatal("initiate:", err)
			}
			defer u.Abort()
			tags, err := agent.UploadParts(ctx, ref, targets)
			if err != nil {
				t.Fatal("parts:", err)
			}
			if err := u.Commit(ctx, tags); err != nil {
				t.Fatal("commit:", err)
			}
			t.Logf("%d bytes, %d part(s) + verification and publication: %s", ref.Size, len(tags), time.Since(started))
			cold := open(t)
			if err := cold.Verify(ctx, ref); err != nil {
				t.Fatal("verify:", err)
			}
			if err := cold.Materialize(ctx, ref.Digest, filepath.Join(t.TempDir(), "tree")); err != nil {
				t.Fatal("materialize:", err)
			}
			target, err := server.DownloadURL(ref.Digest)
			if err != nil {
				t.Fatal(err)
			}
			if err := agent.Download(ctx, ref, target); err != nil {
				t.Fatal("download:", err)
			}
			if _, err := server.s3.put(ctx, server.s3.key(ref.Digest), nil, newOnly(), strings.NewReader("wrong"), 5); !errors.Is(err, s3Status(412)) {
				t.Fatalf("endpoint ignored conditional PUT: %v", err)
			}
			m, err := server.s3.start(ctx, server.s3.key(ref.Digest))
			if err != nil {
				t.Fatal(err)
			}
			defer server.s3.cleanup(m.key, m.query(0))
			tag, err := server.s3.put(ctx, m.key, m.query(1), nil, strings.NewReader("wrong"), 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.complete(ctx, []string{tag}); !errors.Is(err, s3Status(412)) {
				t.Fatalf("endpoint ignored conditional multipart completion: %v", err)
			}
			// Exercise the trusted coordinator path independently.
			if err := os.WriteFile(filepath.Join(src, "other"), []byte("more"), 0600); err != nil {
				t.Fatal(err)
			}
			other, err := server.Snapshot(ctx, src, []string{"."})
			if err != nil {
				t.Fatal("snapshot:", err)
			}
			if err := cold.Verify(ctx, other); err != nil {
				t.Fatal(err)
			}
			var item RemoteObject
			if err := server.WalkRemote(ctx, func(o RemoteObject) error {
				if o.Digest == other.Digest {
					item = o
				}
				return nil
			}); err != nil || item.Size != other.Size {
				t.Fatalf("listing: %v %+v", err, item)
			}
			stale := item
			stale.ETag = `"stale"`
			if err := server.DeleteRemote(ctx, stale); !errors.Is(err, s3Status(412)) {
				t.Fatalf("endpoint ignored conditional delete: %v", err)
			}
			if err := server.DeleteRemote(ctx, item); err != nil {
				t.Fatal(err)
			}
			if err := server.Verify(ctx, other); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("served stale copy: %v", err)
			}
		})
	}
}
