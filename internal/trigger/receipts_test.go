package trigger_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"nebula/internal/pgtest"
	"nebula/internal/trigger"
)

func TestReceiptPages(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { testReceiptPages(t, filepath.Join(t.TempDir(), "history.db")) })
	t.Run("Postgres", func(t *testing.T) { testReceiptPages(t, pgtest.Path(t)) })
}

func testReceiptPages(t *testing.T, path string) {
	_, ledger, _ := fixtureAt(t, path)
	c := ledger.Catalog
	ctx := t.Context()
	publishFeed(t, c, "v1", `a:feed.on("ready",job),b:feed.on("ready",job)`)
	list, err := c.Triggers.Sources(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	s := list[0]
	for i := range 22 {
		raw := []byte(`{"type":"ready","data":{}}`)
		if i == 21 {
			raw = []byte(`{"type":"ignored","data":{}}`)
		}
		if _, err := c.Triggers.Ingest(ctx, s, fmt.Sprint(i), raw, trigger.Limits{Events: 100, Bytes: 1 << 20}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := c.Triggers.Receipts(ctx, "", "integration", 1)
	if err != nil || len(rows) != 21 || rows[0].ID != "21" || len(rows[0].Outcomes) != 0 {
		t.Fatal(rows, err)
	}
	for _, row := range rows[1:] {
		if row.Signal || row.SourceID != s.ID || row.Outcomes["pending"] != 2 {
			t.Fatal(row)
		}
	}
	next, err := c.Triggers.Receipts(ctx, s.ID, "", 2)
	if err != nil || len(next) != 2 || next[0].ReceiptID != rows[20].ReceiptID || next[1].ID != "0" {
		t.Fatal(next, err)
	}
	if rows, err := c.Triggers.Receipts(ctx, "", "another", 1); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}
