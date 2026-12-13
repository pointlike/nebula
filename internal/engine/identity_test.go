package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
)

func TestIdempotencyKey(t *testing.T) {
	const run = "ビルド-β"
	const want = "9d5dc789b132723bf9a918ce5a926f199b059566ddd3b7c9f81335bf98d02c84"
	ctx := t.Context()
	if IdempotencyKey(ctx) != "" || IdempotencyKey(WithInvocation(ctx, "", 127)) != "" {
		t.Fatal("anonymous work acquired a key")
	}
	if IdempotencyKey(WithInvocation(ctx, run, 127)) != want {
		t.Fatal("remote invocation lost its identity")
	}
	if IdempotencyKey(WithInvocation(ctx, run, 128)) == want || IdempotencyKey(WithInvocation(ctx, run+"x", 127)) == want {
		t.Fatal("key shared by distinct steps")
	}
	var logs bytes.Buffer
	r := Run{ID: run}
	for _, attempt := range []int{1, 2} {
		r.work(ctx, Command{ID: 127, attempt: attempt}, "log", func(ctx context.Context, _ json.RawMessage) (Result, error) {
			if got := IdempotencyKey(ctx); got != want {
				t.Fatalf("attempt %d: unexpected key %q", attempt, got)
			}
			io.WriteString(LogWriter(ctx, "stdout", &logs), "ok")
			io.WriteString(LogWriter(ctx, "stderr", nil), "discard")
			return Result{Output: json.RawMessage("null")}, nil
		})
		r.Observe = func(Observation) {}
	}
	if logs.String() != "okok" {
		t.Fatalf("logs: %q", logs.String())
	}
}
