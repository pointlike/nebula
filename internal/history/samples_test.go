package history

import (
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/insights"
)

func TestAnalyticsWritesDoNotInvalidateRunList(t *testing.T) {
	testAnalyticsWritesDoNotInvalidateRunList(t, filepath.Join(t.TempDir(), "history.db"))
}

func testAnalyticsWritesDoNotInvalidateRunList(t *testing.T, path string) {
	ctx := t.Context()
	writer := statsDB(t, path)
	observer, err := OpenAnalytics(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	if err := observer.InitSamples(ctx); err != nil {
		t.Fatal(err)
	}
	revision := func() int64 {
		v, err := observer.Revision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := revision()
	record(t, writer, "job", engine.Event{Kind: engine.Started, At: 10}, engine.Event{Kind: engine.Finished, At: 20})
	after := revision()
	if before == after {
		t.Fatal("missed execution commit")
	}
	catchUp(t, observer)
	if err := observer.Sample(ctx, insights.Sample{At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
	if after != revision() {
		t.Fatal("analytics-only commit woke dashboard")
	}
}

func TestSystemSampleRollup(t *testing.T) {
	testSystemSampleRollup(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSystemSampleRollup(t *testing.T, path string) {
	ctx := t.Context()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InitSamples(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	at := now.Add(-12 * time.Hour)
	for _, sample := range []insights.Sample{
		{At: now.Add(-400 * 24 * time.Hour).UnixMicro(), Agents: 10},
		{At: at.UnixMicro(), Agents: 1, HeapBytes: 2 << 30},
		{At: at.Add(15 * time.Second).UnixMicro(), Agents: 3, HeapBytes: 4 << 30},
		{At: now.UnixMicro(), Agents: 4, MemoryBytes: 32 << 30},
	} {
		if err := s.Sample(ctx, sample); err != nil {
			t.Fatal(err)
		}
	}
	got, interval, err := s.Samples(ctx, at.UnixMicro(), now.Add(time.Second).UnixMicro())
	if err != nil || interval != (4*time.Minute).Microseconds() || len(got) != 2 || got[0].Agents != 2 || got[0].HeapBytes != 3<<30 || got[1].MemoryBytes != 32<<30 {
		t.Fatalf("rollup: %+v interval %d %v", got, interval, err)
	}
	var old int
	if err := s.db.QueryRow("SELECT count(*) FROM system_samples WHERE at<?", now.AddDate(-1, 0, 0).UnixMicro()).Scan(&old); err != nil || old != 0 {
		t.Fatalf("expired rows: %d %v", old, err)
	}
}
