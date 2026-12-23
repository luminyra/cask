//go:build integration

// Package contract exercises the same SQL behavior on each supported dialect.
package contract

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/fp"
)

type row struct {
	ID       int `db:",pk"`
	Email    string
	Name     string
	Priority int
	Note     fp.Option[string]
	Slug     string    `db:",auto"`
	Version  int       `db:",version"`
	Created  time.Time `db:",created"`
	Updated  time.Time `db:",updated"`
}

// Open opens a test pool for an explicitly configured server.
func Open(t *testing.T, driver, env string) *sql.DB {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip("set " + env + " or run make integration")
	}
	return OpenDSN(t, driver, dsn)
}

// OpenDSN opens and verifies a test pool.
func OpenDSN(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	pool, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := pool.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return pool
}

func exec(t *testing.T, db *cask.DB, query string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

// Run checks the shared database behavior.
func Run(t *testing.T, cfg cask.Config, pool *sql.DB) {
	t.Helper()
	db, err := cask.New(pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	system := db.Dialect().Name()
	t.Run("migrate", func(t *testing.T) {
		exec(t, db, "DROP TABLE IF EXISTS cask_migrations")
		exec(t, db, "DROP TABLE IF EXISTS cask_contract")
		typeName, expression := "DATETIME", "name || '-slug'"
		if system == "postgresql" {
			typeName = "TIMESTAMPTZ"
		}
		if system == "mysql" {
			typeName, expression = "DATETIME(6)", "CONCAT(name, '-slug')"
		}
		schema := fmt.Sprintf(`CREATE TABLE cask_contract (id INTEGER PRIMARY KEY, email VARCHAR(128) UNIQUE, name VARCHAR(128) NOT NULL,
			priority INTEGER NOT NULL, note TEXT, slug VARCHAR(140) GENERATED ALWAYS AS (%s) STORED,
			version INTEGER NOT NULL, created %s NOT NULL, updated %s NOT NULL);`, expression, typeName, typeName)
		files := fstest.MapFS{"1_contract.sql": {Data: []byte(schema)}, "3_next.sql": {Data: []byte("SELECT ';';\nSELECT 2;")}}
		if err := db.Migrate(ctx, files); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx, files); err != nil {
			t.Fatal(err)
		}
		files["2_late.sql"] = &fstest.MapFile{Data: []byte("SELECT 1;")}
		if err := db.Migrate(ctx, files); !errors.Is(err, cask.ErrOutOfOrder) {
			t.Fatal(err)
		}
		delete(files, "2_late.sql")
		// An older release lacks the newest file: it starts unless strict.
		older := fstest.MapFS{"1_contract.sql": files["1_contract.sql"]}
		if err := db.Migrate(ctx, older); err != nil {
			t.Fatal(err)
		}
		strictCfg := cfg
		strictCfg.StrictMigrations = true
		strict, err := cask.New(pool, strictCfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := strict.Migrate(ctx, older); !errors.Is(err, cask.ErrChecksum) {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx, fstest.MapFS{"3_next.sql": files["3_next.sql"]}); !errors.Is(err, cask.ErrChecksum) {
			t.Fatal(err)
		}
		files["4_dirty.sql"] = &fstest.MapFile{Data: []byte("-- cask:no-transaction\nSELECT 1; SELECT from_invalid_table FROM cask_missing_table;")}
		if err := db.Migrate(ctx, files); err == nil || errors.Is(err, cask.ErrDirty) {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx, files); !errors.Is(err, cask.ErrDirty) {
			t.Fatal(err)
		}
	})
	table := db.Table[row]("cask_contract")
	t.Run("crud", func(t *testing.T) {
		r := row{ID: 1, Name: "first", Email: "1@example.test", Note: fp.Some("note")}
		if err := table.Insert(ctx, &r); err != nil || r.Version != 1 || r.Slug != "first-slug" || r.Created.IsZero() {
			t.Fatal(r, err)
		}
		if err := table.Insert(ctx, &r); !errors.Is(err, cask.ErrConflict) {
			t.Fatal(err)
		}
		stale := r
		r.Name = "changed"
		if err := table.Update(ctx, &r, &r.Name); err != nil || r.Version != 2 {
			t.Fatal(r, err)
		}
		if err := table.Update(ctx, &stale); !errors.Is(err, cask.ErrStale) {
			t.Fatal(err)
		}
		got, err := table.Get(ctx, 1)
		if err != nil || got.Version != 2 || got.Slug != "changed-slug" || got.Note != fp.Some("note") {
			t.Fatal(got, err)
		}
		if err := table.Delete(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := table.Get(ctx, 1); !errors.Is(err, cask.ErrNotFound) {
			t.Fatal(err)
		}
		if err := table.Update(ctx, &r); !errors.Is(err, cask.ErrNotFound) {
			t.Fatal(err)
		}
	})
	t.Run("batch-and-upsert", func(t *testing.T) {
		rows := []row{{ID: 10, Name: "Ada", Priority: 4, Email: "a@example.test"}, {ID: 11, Name: "Grace", Priority: 4, Email: "b@example.test"}, {ID: 12, Name: "Joy", Priority: 3, Email: "c@example.test"}}
		if err := table.InsertAll(ctx, rows); err != nil {
			t.Fatal(err)
		}
		if (system != "mysql") != (rows[0].Slug == "Ada-slug") || rows[0].Version != 1 {
			t.Fatal(rows)
		}
		original := rows[0].Created
		rows[0].Name = "Ada2"
		if err := table.Upsert(ctx, &rows[0], cask.OnConflict("email"), cask.Set("name")); err != nil || rows[0].Slug != "Ada2-slug" || rows[0].Version != 2 || !rows[0].Created.Equal(original) {
			t.Fatal(rows[0], err)
		}
		rows[0].Name = "ignored"
		if err := table.Upsert(ctx, &rows[0], cask.OnConflict("email"), cask.DoNothing()); err != nil || rows[0].Version != 2 || rows[0].Slug != "Ada2-slug" {
			t.Fatal(rows[0], err)
		}
		rows[0].Name = "Ada3"
		if err := table.UpsertAll(ctx, rows); err != nil {
			t.Fatal(err)
		}
		if got, err := table.Get(ctx, 10); err != nil || got.Name != "Ada3" || got.Version != 3 {
			t.Fatal(got, err)
		}
		if err := table.InsertAll(ctx, []row{{ID: 13, Name: "new", Email: "new@example.test"}, {ID: 10, Name: "duplicate", Email: "extra@example.test"}}); !errors.Is(err, cask.ErrConflict) {
			t.Fatal(err)
		}
		if found, err := table.Exists(ctx, struct{ ID int }{13}); found || err != nil {
			t.Fatal(found, err)
		}
	})
	t.Run("filters-and-cursors", func(t *testing.T) {
		order := cask.Order("-priority", "priority")
		var ids []int
		var cursor string
		for range 4 {
			opts := []cask.FindOption{order, cask.Limit(1)}
			if cursor != "" {
				opts = append(opts, cask.After(cursor))
			}
			page, err := table.Page(ctx, nil, opts...)
			if err != nil || len(page.Items) != 1 {
				t.Fatal(page, err)
			}
			ids = append(ids, page.Items[0].ID)
			cursor = page.Next
			if cursor == "" {
				break
			}
		}
		if !slices.Equal(ids, []int{10, 11, 12}) {
			t.Fatal(ids)
		}
		match := struct {
			Name string `db:"name,iprefix"`
		}{"GRA"}
		if n, err := table.Count(ctx, match); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		if n, err := table.UpdateWhere(ctx, match, cask.Args{"priority": 0}); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		if _, err := table.DeleteWhere(ctx, nil); !errors.Is(err, cask.ErrEmptyFilter) {
			t.Fatal(err)
		}
		if n, err := table.DeleteWhere(ctx, struct {
			Note fp.Option[bool] `db:"note,null"`
		}{fp.Some(false)}); n != 0 || err != nil {
			t.Fatal(n, err)
		}
	})
	t.Run("pages", func(t *testing.T) { pages(t, db) })
	t.Run("transactions", func(t *testing.T) {
		abort := errors.New("abort")
		called := false
		err := db.Tx(ctx, func(tx context.Context) error {
			if db.TxOf(tx) == nil || db.Conn(tx) != db.TxOf(tx) {
				t.Fatal("transaction not propagated")
			}
			return db.Tx(tx, func(tx context.Context) error {
				db.AfterCommit(tx, func(context.Context) { called = true })
				_, err := table.DeleteWhere(tx, struct{ ID int }{12})
				if err != nil {
					return err
				}
				return abort
			})
		})
		if !errors.Is(err, abort) || called {
			t.Fatal(err, called)
		}
		if _, err := table.Get(ctx, 12); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(db.OnReplica(ctx), "DELETE FROM cask_contract"); !errors.Is(err, cask.ErrReadOnly) {
			t.Fatal(err)
		}
	})
	t.Run("row-locks", func(t *testing.T) { lockRows(t, db, table, system == "sqlite") })
	t.Run("generated-keys", func(t *testing.T) {
		exec(t, db, "DROP TABLE IF EXISTS cask_generated_keys")
		id := "INTEGER PRIMARY KEY"
		switch system {
		case "postgresql":
			id = "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY"
		case "mysql":
			id = "BIGINT AUTO_INCREMENT PRIMARY KEY"
		}
		exec(t, db, "CREATE TABLE cask_generated_keys (id "+id+", name VARCHAR(128) NOT NULL)")
		type generated struct {
			ID   int64 `db:",pk,auto"`
			Name string
		}
		table := db.Table[generated]("cask_generated_keys")
		inserted := generated{Name: "first"}
		if err := table.Insert(t.Context(), &inserted); err != nil || inserted.ID == 0 {
			t.Fatalf("insert = %+v, %v", inserted, err)
		}
		batch := []generated{{Name: "second"}, {Name: "third"}}
		if err := table.InsertAll(t.Context(), batch); err != nil || batch[0].ID != 0 || batch[1].ID != 0 {
			t.Fatalf("batch = %+v, %v", batch, err)
		}
		if n, err := table.Count(t.Context(), nil); err != nil || n != 3 {
			t.Fatalf("stored rows = %d, %v", n, err)
		}
	})
	t.Run("upsert-all-reload", func(t *testing.T) {
		exec(t, db, "DROP TABLE IF EXISTS cask_accounts")
		id, typeName := "INTEGER PRIMARY KEY", "DATETIME"
		switch system {
		case "postgresql":
			id, typeName = "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY", "TIMESTAMPTZ"
		case "mysql":
			id, typeName = "BIGINT AUTO_INCREMENT PRIMARY KEY", "DATETIME(6)"
		}
		exec(t, db, fmt.Sprintf(`CREATE TABLE cask_accounts (id %s, tenant INTEGER NOT NULL, email VARCHAR(128) NOT NULL,
			name VARCHAR(128) NOT NULL, version INTEGER NOT NULL, created %s NOT NULL, UNIQUE (email), UNIQUE (tenant, email))`, id, typeName))
		type account struct {
			ID      int64 `db:",pk,auto"`
			Tenant  int
			Email   string
			Name    string
			Version int       `db:",version"`
			Created time.Time `db:",created"`
		}
		table := db.Table[account]("cask_accounts")
		for _, opts := range [][]cask.UpsertOption{{cask.OnConflict("email")}, {cask.OnConflict("tenant", "email")}} {
			exec(t, db, "DELETE FROM cask_accounts")
			rows := []account{{Tenant: 1, Email: "a@example.test", Name: "a"}, {Tenant: 1, Email: "b@example.test", Name: "b"}}
			for range 3 {
				if err := table.UpsertAll(ctx, rows, opts...); err != nil {
					t.Fatal(err)
				}
			}
			for _, r := range rows {
				stored, err := table.First(ctx, cask.Args{"email": r.Email})
				if err != nil || r.ID != stored.ID || r.Version != 3 || stored.Version != 3 || !r.Created.Equal(stored.Created) {
					t.Fatalf("%v: row %+v, stored %+v, %v", opts, r, stored, err)
				}
			}
			r := rows[0]
			r.Name = "updated"
			if err := table.Update(ctx, &r); err != nil || r.Version != 4 {
				t.Fatalf("%v: update after UpsertAll: %+v, %v", opts, r, err)
			}
		}
	})
	t.Run("normalized-batch-keys", func(t *testing.T) {
		// The database returns a key spelled otherwise than the one
		// written: padded by CHAR, or in the stored case under a
		// case-insensitive collation.
		exec(t, db, "DROP TABLE IF EXISTS cask_handles")
		key, typeName := "VARCHAR(16) COLLATE NOCASE", "DATETIME"
		switch system {
		case "postgresql":
			key, typeName = "CHAR(16)", "TIMESTAMPTZ"
		case "mysql":
			key, typeName = "VARCHAR(16) COLLATE utf8mb4_0900_ai_ci", "DATETIME(6)"
		}
		exec(t, db, fmt.Sprintf("CREATE TABLE cask_handles (handle %s NOT NULL PRIMARY KEY, n INTEGER NOT NULL, version INTEGER NOT NULL, created %s NOT NULL)", key, typeName))
		type handle struct {
			Handle  string `db:",pk"`
			N       int
			Version int       `db:",version"`
			Created time.Time `db:",created"`
		}
		// Every write gets a later time, so an overwritten created shows.
		var tick atomic.Int64
		ticking := cfg
		ticking.Now = func() time.Time {
			return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(tick.Add(1)) * time.Hour)
		}
		tdb, err := cask.New(pool, ticking)
		if err != nil {
			t.Fatal(err)
		}
		table := tdb.Table[handle]("cask_handles")
		first := []handle{{Handle: "ada", N: 1}, {Handle: "Bob", N: 1}}
		if err := table.InsertAll(ctx, first); err != nil {
			t.Fatalf("insert: %v", err)
		}
		again := []handle{{Handle: "ada", N: 2}, {Handle: "Bob", N: 2}}
		if system != "postgresql" {
			again[0].Handle, again[1].Handle = "ADA", "bob"
		}
		for range 2 {
			if err := table.UpsertAll(ctx, again); err != nil {
				t.Fatalf("upsert: %v", err)
			}
		}
		for i, r := range again {
			if r.Version != 3 || !r.Created.Equal(first[i].Created) {
				t.Fatalf("row %+v, first %+v", r, first[i])
			}
		}
	})
	t.Run("statement-timeout-hook", func(t *testing.T) {
		bounded := cfg
		bounded.Hook = func(ctx context.Context, _ cask.Statement) (context.Context, func(error)) {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			return ctx, func(error) { cancel() }
		}
		hooked, err := cask.New(pool, bounded)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, hooked, "DROP TABLE IF EXISTS cask_hooked")
		exec(t, hooked, "CREATE TABLE cask_hooked (id INTEGER PRIMARY KEY)")
		for i := range 3 {
			if err := hooked.Tx(ctx, func(ctx context.Context) error {
				_, err := hooked.Exec(ctx, "INSERT INTO cask_hooked (id) VALUES (@id)", cask.Args{"id": i + 1})
				return err
			}); err != nil {
				t.Fatalf("transaction %d: %v", i, err)
			}
		}
		if n, err := hooked.Get[int](ctx, "SELECT COUNT(*) FROM cask_hooked"); err != nil || n != 3 {
			t.Fatalf("committed rows = %d, %v", n, err)
		}
	})
	t.Run("unchanged-update", func(t *testing.T) {
		exec(t, db, "DROP TABLE IF EXISTS cask_plain")
		exec(t, db, "CREATE TABLE cask_plain (id INTEGER PRIMARY KEY, body VARCHAR(128) NOT NULL)")
		type plain struct {
			ID   int `db:",pk"`
			Body string
		}
		table := db.Table[plain]("cask_plain")
		r := plain{ID: 1, Body: "same"}
		if err := table.Insert(t.Context(), &r); err != nil {
			t.Fatal(err)
		}
		// MySQL counts changed rows by default, so this update affects none.
		if err := table.Update(t.Context(), &r); err != nil {
			t.Fatalf("unchanged update: %v", err)
		}
		if err := table.Update(t.Context(), &plain{ID: 2, Body: "same"}); !errors.Is(err, cask.ErrNotFound) {
			t.Fatalf("missing update: %v", err)
		}
	})
	t.Run("time-keys", func(t *testing.T) {
		exec(t, db, "DROP TABLE IF EXISTS cask_samples")
		typeName := "DATETIME"
		switch system {
		case "postgresql":
			typeName = "TIMESTAMPTZ"
		case "mysql":
			typeName = "DATETIME(6)"
		}
		exec(t, db, fmt.Sprintf("CREATE TABLE cask_samples (device VARCHAR(32) NOT NULL, at %s NOT NULL, value INTEGER NOT NULL, created %s NOT NULL, PRIMARY KEY (device, at))", typeName, typeName))
		type sample struct {
			Device  string    `db:",pk"`
			At      time.Time `db:",pk"`
			Value   int
			Created time.Time `db:",created"`
		}
		table := db.Table[sample]("cask_samples")
		zone := time.FixedZone("UTC+8", 8*60*60)
		at := time.Date(2026, 12, 9, 12, 0, 0, 123456789, time.UTC)
		rows := []sample{{Device: "utc", At: at, Value: 1}, {Device: "zone", At: at.In(zone), Value: 2}}
		if err := table.UpsertAll(t.Context(), rows); err != nil || rows[0].Created.IsZero() {
			t.Fatalf("insert = %+v, %v", rows, err)
		}
		rows[1].Value = 3
		if err := table.UpsertAll(t.Context(), rows); err != nil {
			t.Fatalf("update = %+v, %v", rows, err)
		}
	})
	t.Run("raw-sql-helpers", func(t *testing.T) {
		d := db.Dialect()
		exec(t, db, "DROP TABLE IF EXISTS cask_raw")
		typeName := "INTEGER"
		switch {
		case d.Is(cask.Postgres):
			typeName = "TIMESTAMPTZ"
		case d.Is(cask.MySQL(nil)):
			typeName = "DATETIME(6)"
		}
		exec(t, db, "CREATE TABLE cask_raw (id INTEGER PRIMARY KEY, at "+typeName+", note VARCHAR(32) NOT NULL)")
		at := time.Date(2026, 12, 18, 9, 30, 0, 123456000, time.FixedZone("UTC+8", 8*60*60))
		insert := d.Rebind("INSERT INTO cask_raw (id, at, note) VALUES (?, ?, '?') -- ?")
		err := db.Tx(ctx, func(ctx context.Context) error {
			tx := db.TxOf(ctx)
			if _, err := tx.ExecContext(ctx, insert, 1, d.TimeArg(at)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, insert, 2, d.TimeArg(time.Time{}))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Pool().ExecContext(ctx, insert, 1, nil)
		if d.Classify(err) != cask.Conflict {
			t.Fatalf("duplicate key classified as %d: %v", d.Classify(err), err)
		}
		var got, null time.Time
		var note string
		query := d.Rebind("SELECT a.at, b.at, a.note FROM cask_raw a, cask_raw b WHERE a.id = ? AND b.id = ?")
		if err := db.Pool().QueryRowContext(ctx, query, 1, 2).Scan(cask.ScanTime(&got), cask.ScanTime(&null), &note); err != nil {
			t.Fatal(err)
		}
		if !got.Equal(at) || got.Location() != time.UTC || !null.IsZero() || note != "?" {
			t.Fatalf("read %v, %v, %q", got, null, note)
		}
	})
	t.Run("time-fields", func(t *testing.T) {
		type job struct {
			ID   int `db:",pk"`
			At   cask.Time
			Note string
		}
		at := time.Date(2026, 12, 23, 9, 30, 0, 123456000, time.FixedZone("UTC+8", 8*60*60))
		exec(t, db, "DELETE FROM cask_raw")
		jobs := db.Table[job]("cask_raw")
		if err := jobs.InsertAll(ctx, []job{{ID: 1, At: cask.Time{Time: at}}, {ID: 2}}); err != nil {
			t.Fatal(err)
		}
		got, err := db.List[job](ctx, "SELECT * FROM cask_raw WHERE at = @at OR at IS NULL ORDER BY id", cask.Args{"at": cask.Time{Time: at}})
		if err != nil || !slices.Equal(got, []job{{ID: 1, At: cask.Time{Time: at.UTC()}}, {ID: 2}}) {
			t.Fatalf("read %+v, %v", got, err)
		}
	})
	t.Run("concurrent-migrations", func(t *testing.T) {
		exec(t, db, "DROP TABLE IF EXISTS cask_migrations")
		exec(t, db, "DROP TABLE IF EXISTS cask_migration_marks")
		files := fstest.MapFS{
			"1_marks.sql": {Data: []byte("CREATE TABLE cask_migration_marks (id INTEGER PRIMARY KEY);")},
			"2_seed.sql":  {Data: []byte("INSERT INTO cask_migration_marks VALUES (1);")},
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		var group sync.WaitGroup
		for range 4 {
			group.Go(func() {
				if err := db.Migrate(ctx, files); err != nil {
					t.Error(err)
				}
			})
		}
		group.Wait()
		if n, err := db.Get[int](ctx, "SELECT COUNT(*) FROM cask_migration_marks"); err != nil || n != 1 {
			t.Fatalf("migration marks = %d, %v", n, err)
		}
	})
}

// Replicas gives each connection a different session-local row and checks routing.
func Replicas(t *testing.T, dialect cask.Dialect, open func(*testing.T) *sql.DB) {
	t.Helper()
	ctx := t.Context()
	pools := make([]*sql.DB, 3)
	for i := range pools {
		pool := open(t)
		pool.SetMaxOpenConns(1)
		if _, err := pool.ExecContext(ctx, "CREATE TEMPORARY TABLE cask_replica_marker (value INTEGER)"); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, fmt.Sprintf("INSERT INTO cask_replica_marker VALUES (%d)", i)); err != nil {
			t.Fatal(err)
		}
		pools[i] = pool
	}
	db, err := cask.New(pools[0], cask.Config{Dialect: dialect, Replicas: pools[1:]})
	if err != nil {
		t.Fatal(err)
	}
	const query = "SELECT value FROM cask_replica_marker"
	onReplica := db.OnReplica(ctx)
	for _, want := range []int{1, 2, 1} {
		if got, err := db.Get[int](onReplica, query); err != nil || got != want {
			t.Fatalf("replica value = %d, %v; want %d", got, err, want)
		}
	}
	if _, err := db.Exec(onReplica, "DELETE FROM cask_replica_marker"); !errors.Is(err, cask.ErrReadOnly) {
		t.Fatalf("replica write: %v", err)
	}
	if err := db.Tx(ctx, func(txCtx context.Context) error {
		if got, err := db.Get[int](db.OnReplica(txCtx), query); err != nil || got != 0 {
			return fmt.Errorf("transaction value = %d, %v; want primary value 0", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func lockRows(t *testing.T, db *cask.DB, table *cask.Table[row], sqlite bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := table.Find(ctx, nil, cask.ForUpdate()); !errors.Is(err, cask.ErrInvalid) {
		t.Fatal(err)
	}
	if sqlite {
		if err := db.Tx(ctx, func(in context.Context) error {
			rows, err := table.Find(in, nil, cask.SkipLocked())
			if err == nil && len(rows) != 3 {
				return fmt.Errorf("unexpected rows %d", len(rows))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	locked, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- db.Tx(ctx, func(in context.Context) error {
			_, err := table.First(in, struct{ ID int }{10}, cask.ForUpdate())
			if err != nil {
				return err
			}
			close(locked)
			select {
			case <-release:
				return nil
			case <-in.Done():
				return in.Err()
			}
		})
	}()
	select {
	case <-locked:
	case err := <-first:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	err := db.Tx(ctx, func(in context.Context) error {
		rows, err := table.Find(in, nil, cask.SkipLocked())
		if err == nil && (len(rows) != 2 || rows[0].ID != 11) {
			return fmt.Errorf("SKIP LOCKED returned %+v", rows)
		}
		return err
	})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// Retry induces a serialization failure or deadlock and verifies replay.
func Retry(t *testing.T, db *cask.DB, mysql bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, q := range []string{"DROP TABLE IF EXISTS cask_retries", "CREATE TABLE cask_retries (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)", "INSERT INTO cask_retries VALUES (1,0),(2,0)"} {
		exec(t, db, q)
	}
	var attempts atomic.Int32
	var ready atomic.Int32
	barrier := make(chan struct{})
	results := make(chan error, 2)
	for _, key := range []int{1, 2} {
		go func() {
			attempt := 0
			opts := sql.TxOptions{Isolation: sql.LevelSerializable}
			if mysql {
				opts = sql.TxOptions{}
			}
			results <- db.TxWith(ctx, opts, func(tx context.Context) error {
				attempt++
				attempts.Add(1)
				const update = "UPDATE cask_retries SET n=n+1 WHERE id=@id"
				if attempt == 1 {
					var err error
					if mysql {
						_, err = db.Exec(tx, update, cask.Args{"id": key})
					} else {
						_, err = db.Get[int](tx, "SELECT n FROM cask_retries WHERE id=1")
					}
					if ready.Add(1) == 2 {
						close(barrier)
					}
					if err != nil {
						return err
					}
					select {
					case <-barrier:
					case <-ctx.Done():
						return ctx.Err()
					}
				} else if mysql {
					if _, err := db.Exec(tx, update, cask.Args{"id": key}); err != nil {
						return err
					}
				}
				target := 1
				if mysql {
					target = 3 - key
				}
				_, err := db.Exec(tx, update, cask.Args{"id": target})
				return err
			})
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	want := []int{2, 0}
	if mysql {
		want = []int{2, 2}
	}
	got, err := db.List[int](ctx, "SELECT n FROM cask_retries ORDER BY id")
	if attempts.Load() < 3 || err != nil || !slices.Equal(got, want) {
		t.Fatalf("attempts %d rows %v, error %v", attempts.Load(), got, err)
	}
}
