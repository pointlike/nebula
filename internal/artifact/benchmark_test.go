package artifact_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"nebula/internal/artifact"
)

// Keep payload bytes constant so per-entry overhead is visible. The throughput
// denominator is the source bytes, not the larger tar archive.
func BenchmarkArtifactTree(b *testing.B) {
	n := 1_000
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		n = 100_000
	}
	for _, files := range []int{1, n} {
		b.Run(fmt.Sprintf("files=%d/KiB=%d", files, n), func(b *testing.B) {
			const block = 1024
			src := b.TempDir()
			data := make([]byte, n*block/files)
			content := rand.NewChaCha8([32]byte{})
			for i := range files {
				dir := filepath.Join(src, fmt.Sprintf("dir%04d", i/100))
				if i%100 == 0 {
					if err := os.Mkdir(dir, 0755); err != nil {
						b.Fatal(err)
					}
				}
				content.Read(data)
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("unit%d.c", i)), data, 0644); err != nil {
					b.Fatal(err)
				}
			}
			store, err := artifact.Open(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			all := []string{"."}
			ref, err := store.Snapshot(b.Context(), src, all)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("resnapshot", func(b *testing.B) {
				b.SetBytes(int64(n * block))
				b.ReportAllocs()
				for b.Loop() {
					if got, err := store.Snapshot(b.Context(), src, all); err != nil || got != ref {
						b.Fatalf("snapshot: %v, %v; want %v", got, err, ref)
					}
				}
			})
			b.Run("verify", func(b *testing.B) {
				b.SetBytes(int64(n * block))
				b.ReportAllocs()
				for b.Loop() {
					if err := store.Verify(b.Context(), ref); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("receive", func(b *testing.B) {
				dest := filepath.Join(b.TempDir(), "peer")
				var peer *artifact.Store
				b.SetBytes(int64(n * block))
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					if err := os.RemoveAll(dest); err != nil {
						b.Fatal(err)
					}
					var err error
					peer, err = artifact.Open(dest)
					if err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
					in, err := store.Archive(ref.Digest)
					if err != nil {
						b.Fatal(err)
					}
					err = peer.Receive(b.Context(), ref, in)
					in.Close()
					if err != nil {
						b.Fatal(err)
					}
				}
				if err := peer.Verify(b.Context(), ref); err != nil {
					b.Fatal(err)
				}
			})
			b.Run("materialize", func(b *testing.B) {
				dest := filepath.Join(b.TempDir(), "work")
				b.SetBytes(int64(n * block))
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					if err := os.RemoveAll(dest); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
					if err := store.Materialize(b.Context(), ref.Digest, dest); err != nil {
						b.Fatal(err)
					}
				}
				if got, err := store.Snapshot(b.Context(), dest, all); err != nil || got != ref {
					b.Fatalf("materialized tree: %v, %v; want %v", got, err, ref)
				}
			})
		})
	}
}
