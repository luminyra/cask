//go:build integration

package contract

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/luminyra/cask"
)

type pageRow struct {
	ID       int `db:",pk"`
	Priority int
	Label    string
	At       time.Time
	Wait     time.Duration
	Score    float64
}

// pages checks that walking cursors returns every row once and in the order
// of an unpaged query, whatever mix of directions sorts them, with many rows
// sharing each sort value and page breaks falling inside such runs.
func pages(t *testing.T, db *cask.DB) {
	t.Helper()
	ctx := t.Context()
	timestamp := map[string]string{"postgresql": "TIMESTAMPTZ", "mysql": "DATETIME(6)", "sqlite": "DATETIME"}[db.Dialect().Name()]
	exec(t, db, "DROP TABLE IF EXISTS cask_pages")
	exec(t, db, "CREATE TABLE cask_pages (id INTEGER PRIMARY KEY, priority INTEGER NOT NULL, label VARCHAR(32) NOT NULL, at "+timestamp+
		" NOT NULL, wait BIGINT NOT NULL, score DOUBLE PRECISION NOT NULL)")
	exec(t, db, "CREATE INDEX cask_pages_at ON cask_pages (at, id)")
	table := db.Table[pageRow]("cask_pages")
	base := time.Date(2026, 1, 2, 3, 4, 5, 678901000, time.UTC)
	var rows []pageRow
	for i := range 48 {
		rows = append(rows, pageRow{
			ID: i + 1, Priority: i * 7 % 3, Label: []string{"", "a", "B", "b", "é"}[i%5],
			At: base.Add(time.Duration(i*5%4) * time.Microsecond), Wait: time.Duration(i*11%4-1) * time.Second, Score: float64(i%3) / 3,
		})
	}
	if err := table.InsertAll(ctx, rows); err != nil {
		t.Fatal(err)
	}
	keys := []string{"id", "priority", "label", "at", "wait", "score"}
	for _, spec := range []string{
		"", "-id", "at", "-at", "at,-id", "-at,id", "wait", "-wait,id", "score,-priority", "-score,priority,-id",
		"priority,-label,at", "-priority,label,-at,id", "label,-wait", "-label,-score,wait,-id",
	} {
		order := cask.Order(spec, keys...)
		for _, filter := range []any{nil, cask.Args{"priority": 1}} {
			want := ids(t, ctx, table, filter, order)
			for _, size := range []int{1, 5, 16} {
				got, cursor := []int(nil), ""
				for range len(rows) + 1 {
					page, err := table.Page(ctx, filter, order, cask.Limit(size), cask.After(cursor))
					if err != nil {
						t.Fatalf("order %q, size %d: %v", spec, size, err)
					}
					for _, r := range page.Items {
						got = append(got, r.ID)
					}
					if cursor = page.Next; cursor == "" {
						break
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("order %q, filter %v, size %d:\n got %v\nwant %v", spec, filter, size, got, want)
				}
			}
		}
	}
}

func ids(t *testing.T, ctx context.Context, table *cask.Table[pageRow], filter any, order cask.Ordering) []int {
	t.Helper()
	rows, err := table.Find(ctx, filter, order)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}
