<img align="right" src="https://images.luminyra.dev/luminyra/github/cask/logo-v5.webp" alt="A round wooden barrel holding rows of index cards." width="96" height="96">

# cask

cask is a lightweight ORM for Go 1.27 and later. It works with an existing
`database/sql` pool and supports PostgreSQL, MySQL and SQLite. Use handwritten
SQL with named parameters for custom queries, or map a struct to a table for
typed CRUD, batching, filtering and cursor pagination. SQL migrations use
versioned files and record their checksums in the database.

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/cask/cover-v4.webp" alt="Three index cards sit inside an open wooden cask." width="640">
</p>

LIKE filters use `!` as the escape character on all dialects, including MySQL with `NO_BACKSLASH_ESCAPES`. The shared result scan cache holds up to 1,024 plans and evicts the least recently used plan.

Struct filters bind `[]byte` comparisons as scalar values. An empty slice binds an empty blob and a nil slice binds SQL NULL. Use the `null` operator to match NULL. For `in`, nil omits the condition and an empty list matches nothing.

## Quickstart

```go
package main

import (
    "context"
    "database/sql"
    "fmt"

    "github.com/luminyra/cask"
    _ "modernc.org/sqlite"
)

type User struct {
    ID   int64 `db:",pk"`
    Name string
}

func main() {
    ctx := context.Background()
    pool, err := sql.Open("sqlite", ":memory:")
    check(err)
    defer pool.Close()
    pool.SetMaxOpenConns(1)

    db, err := cask.New(pool, cask.Config{Dialect: cask.SQLite})
    check(err)
    _, err = db.Exec(ctx, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)")
    check(err)

    users := db.Table[User]("users")
    check(users.Insert(ctx, &User{ID: 1, Name: "Ada"}))
    user, err := db.Get[User](ctx, "SELECT id, name FROM users WHERE id = @id", cask.Args{"id": 1})
    check(err)
    fmt.Println(user.Name)
}

func check(err error) {
    if err != nil {
        panic(err)
    }
}
```

<p align="center">
  <a href="https://images.luminyra.dev/luminyra/github/cask/demo-v4.webp"><img src="https://images.luminyra.dev/luminyra/github/cask/demo-v4.webp" alt="Bind 1 to @id and read a User with ID 1 and name Ada." width="760"></a>
</p>

In a service, put a `cask.PoolConfig` in the configuration and let `cask.Open`
open the pool and the DB on it in one step. Its tags work with
`github.com/luminyra/conf` and TOML decoders, `Open` checks the settings, and
its errors never quote the URL. The DB owns the pool, and `Close` closes it:

```go
type Config struct {
    Database cask.PoolConfig `toml:"database"`
}

import "github.com/luminyra/cask/postgres"

db, err := cask.Open(postgres.Driver, cfg.Database, cask.Config{Dialect: cask.Postgres})
```

`PoolConfig.OpenPool` opens only the `*sql.DB`, for a replica or for a pool
that `New` shares with other code. A zero size or duration means its default,
whether the configuration came from conf or from code; a negative one turns the
limit off.

```toml
[database]
url = "postgres://app@db:5432/app"
password = "s3cret" # optional: added to the URL, and hidden in logs
max_open_conns = 20
```

### PostgreSQL

`cask.Postgres` works with any PostgreSQL driver. The driver of
`github.com/luminyra/cask/postgres`, a module of its own, is pgx's with one
difference: before it uses a pooled connection, it looks whether the server
has closed it, and has `database/sql` take another. pgx alone looks only at
one that was not used for a second. So after a restart of the server, the
first statements do not fail. The look takes no round trip, well under a
microsecond; on Windows it does nothing. As with pgx, the files that the URL
names, such as a password file or a certificate, are read for each new
connection. An error about the URL quotes nothing of it, where pgx's can show
the password. `sql.Open(postgres.Driver, url)` gives the same to code without
cask.

For a service that already owns a primary `*pgxpool.Pool`, call
`postgres.MigratePool(ctx, pool, files)` outside application transactions.
It runs the same migrations and checksum checks as `DB.Migrate`. Success
returns the session to the pool. Failure discards that session so the next
borrower cannot inherit an advisory lock. The service still owns the pool.

### MySQL and SQLite

For MySQL, use the dialect from
`github.com/luminyra/cask/mysql` to classify duplicate-key errors and deadlocks.
With modernc.org/sqlite, add `_time_format=sqlite` to the DSN so that times
outside UTC can be read back. MySQL counts changed rows, so `UpdateWhere`
skips rows that already hold the new values unless the DSN sets
`clientFoundRows=true`.

A MySQL DSN such as `app@tcp(db:3306)/shop` is not a URL, so `OpenPool`
cannot add `Password` to it. Let `mysql.DSN` do that, and open the result:

```go
dsn, err := mysql.DSN(cfg.Database)
if err != nil {
    return err
}
cfg.Database.URL, cfg.Database.Password = dsn, ""
db, err := cask.Open("mysql", cfg.Database, cask.Config{Dialect: mysql.Dialect})
```

## Behavior

- Queries bind named values and require every mapped field to have a column.
  A pointer to a nested joined row stays nil when all of its columns are NULL.
  Use a finite projection struct for recursive models.
- Transactions are carried by context. Name the callback parameter `ctx` so
  it shadows the outer context: a call given the outer context runs outside
  the transaction. Run `go tool caskvet ./...` to report such calls, after
  `go get -tool github.com/luminyra/cask/caskvet/cmd/caskvet`. It also
  reports outside contexts reached through fields, such as `s.ctx`, and
  through methods, such as `r.Context()`. Pass `-tags`, as in
  `go tool caskvet -tags=integration ./...`, to check files behind build
  constraints.
  Serialization failures and deadlocks can retry the entire callback.
  Schedule external effects with `AfterCommit` or stage messages in
  dove/outbox with `TxOf`.
- After a restart of the server, or when it ended their sessions, the pooled
  connections are lost. Two things keep that from your callers. The driver of
  [`cask/postgres`](#postgresql) does not use a connection once the server has
  closed it. And when one is lost while `Tx` begins, `Tx` begins again on
  another, at most twice and for five seconds; so does a statement that the
  driver says it never sent, as may happen in a full pool. With pgx's own
  driver that is not enough for a pool with several lost connections. Nothing
  that may have reached the server runs again but the BEGIN: a transaction that
  loses its connection later fails, and so does a statement outside a
  transaction that was under way. While the server is away, both fail at once.
- **When the connection is lost at COMMIT, `Tx` fails though the transaction
  may be in the database.** Nobody can tell from the error. Before you run it
  again, look whether it is there, or make it safe to run twice, such as with
  a unique key of the request.
- Read replicas are opt-in per context. A transaction always stays on the
  primary. Register `DB.Ping` as a readiness check for every configured pool.
- Use `Table.Update` with a version column for optimistic locking. Upserts
  increment the version when they update a row and skip the version comparison.
  Generated fields in batch writes are filled on PostgreSQL and SQLite when
  the application supplies primary keys. MySQL omits `InsertAll` backfill.
  Where `UpsertAll` cannot use RETURNING, on MySQL or with a generated
  primary key, it reads auto, created and version fields back by conflict
  key, unless the conflict key itself is generated. A key the database
  returns spelled otherwise, padded by `CHAR(n)` or in the stored case
  under a case-insensitive collation, is read back row by row.
- `UpdateWhere` sets updated columns and increments the version itself;
  naming a managed column in its `set` fails with `ErrInvalid`.
- Cursor pagination uses stable, non-nullable sort columns. `Page` rejects a
  sort field that can hold NULL, a pointer, `fp.Option` or a Valuer such as
  `sql.NullString`, with `ErrBadCursor`, whatever the rows hold. Tokens carry
  sort keys and a table and order fingerprint. They are unsigned and should
  be treated as opaque.
- A later page costs as little as the first when an index holds the filtered
  columns and then the sort columns, such as `(app, created_at, id)`. The
  condition starts with a bound on the first sort column, from which
  PostgreSQL and SQLite start reading the index. MySQL may still read the
  index from its beginning to satisfy the order, which takes longer the
  further the page is.
- Migrations are forward-only. Keep the names and bytes of applied files.
  PostgreSQL migration waiters retry the session lock every 100 ms outside
  a transaction so concurrent index builds can finish. A context deadline
  bounds the wait. Upgrade all migrating instances before starting a
  concurrent index build, or run one migrator at a time.
  When nontransactional DDL partially applies, inspect the schema before
  repairing the unfinished migration record. An older release whose files
  stop before the newest applied migration still starts, with a warning
  once per process,
  so rolling deployments and rollbacks work; set `Config.StrictMigrations`
  to refuse instead.
- The configured hook observes SQL templates and completion errors.
  Keep parameter values out of the SQL template. A panic in a hook propagates.
  The context a hook returns runs the statement; for begin, commit and
  rollback it is not used, so a transaction lasts as long as the context
  given to `Tx`.
- A statement with more bound values than the dialect accepts, 32766 for
  SQLite and 65535 otherwise, as a long `in` list can bind, fails with
  `ErrInvalid` before it reaches the driver. cask cannot tell from the pool
  whether a MySQL DSN sets `interpolateParams=true`, which lifts the server's
  limit, so the check applies there too: split such a list into several
  queries, or send that statement through `DB.Conn` or `DB.Pool`, which cask
  does not check.

## SQL outside cask

Libraries that keep their own tables run statements on `DB.TxOf(ctx)` or
`DB.Pool()` directly. The dialect gives them what cask does internally:

```go
d := db.Dialect()
if !d.Is(cask.Postgres) && !d.Is(cask.SQLite) {
    return fmt.Errorf("unsupported dialect %s", d.Name())
}
_, err := db.TxOf(ctx).ExecContext(ctx,
    d.Rebind("INSERT INTO jobs (id, due) VALUES (?, ?)"), id, d.TimeArg(due))
if d.Classify(err) == cask.Conflict {
    // A concurrent transaction inserted the same key first.
}
err = db.Pool().QueryRowContext(ctx, d.Rebind("SELECT due FROM jobs WHERE id = ?"), id).
    Scan(cask.ScanTime(&due))
```

- `SplitName` checks a table name or prefix from a configuration, which the
  library writes into its SQL unquoted, and splits off the schema:
  `cask.SplitName("ops.jobs", 55)` returns `"ops"` and `"jobs"`. Letters may
  have either case. The limit is for the name after the schema, zero for
  none; PostgreSQL cuts identifiers to 63 bytes, so pass 63 less the longest
  suffix the library appends.
- `Is` compares databases, not classifiers: every MySQL dialect is MySQL.
- `Rebind` numbers `?` placeholders as `$1`, `$2` and so on for PostgreSQL
  and leaves the query alone elsewhere. A `?` in a string, quoted
  identifier, dollar-quoted string or comment stays. Write the jsonb
  operators `?`, `?|` and `?&` as `jsonb_exists`, `jsonb_exists_any` and
  `jsonb_exists_all`.
- `Classify` returns `Conflict` for a unique or primary key violation and
  `Retryable` for a serialization failure, deadlock or busy database, from
  the raw driver error or one cask wrapped: PostgreSQL SQLSTATEs from pgx
  and lib/pq, modernc.org/sqlite extended codes, and MySQL error numbers
  with the dialect from `cask/mysql`.
- `TimeArg` and `ScanTime` store a timestamp as `TIMESTAMPTZ` on
  PostgreSQL, `DATETIME(6)` on MySQL (with `parseTime=true`) and an
  `INTEGER` of Unix microseconds on SQLite, the zero time as NULL, and read
  it back in UTC. `Table` keeps encoding `time.Time` fields with the
  driver instead.
- `cask.Time` is the same column as a struct field, for `Get`, `List`, `All`
  and `Table`: a `time.Time` that reads both layouts, and that cask encodes
  for the dialect when it is a parameter or a field to write. The zero time
  is NULL, so `Page` does not sort by one.

  ```go
  type job struct {
      ID        string
      Due, Done cask.Time
  }
  jobs, err := db.List[job](ctx, "SELECT id, due, done FROM jobs WHERE due <= @now",
      cask.Args{"now": cask.Time{Time: time.Now()}})
  ```

## Integration tests

`github.com/luminyra/cask/casktest`, a module of its own that brings pgx,
gives each test a schema of its own in one PostgreSQL database, so that tests
and packages run side by side:

```go
func TestStore(t *testing.T) {
    db := casktest.Open(t, "SHOP_TEST_DATABASE_URL", migrations.FS)
    // ...
}
```

`Open` creates the schema in the database whose URL the environment variable
holds, runs the migrations in it (`nil` for none), and drops it when the test
ends. `casktest.URL` returns a URL that selects the new schema, for a program
under test that opens its own pool. Both fail the test when the variable is
not set, so that an integration suite does not pass without running; call
`t.Skip` first in a suite that may be left out.

## Scope

cask leaves relationships and preloading, change tracking, schema generation
from structs, soft-delete conditions, and reverse migrations to the
application. It uses handwritten SQL and typed operations. Migration repair
uses the database directly. Connection pools, sharding, and cross-database
transactions are application concerns.

## Benchmarks

On in-memory SQLite on an Apple M4, Go 1.27.3, the following are medians
from 10 samples.

| Operation | Handwritten SQL | cask |
| --- | ---: | ---: |
| Get one row | 3.291 µs | 3.600 µs |
| List 100 rows | 20.55 µs | 21.43 µs |
| Insert 1,000 rows in one transaction | 0.452 ms | 0.511 ms |

A loop of 1,000 `Insert` calls in one transaction took 2.342 ms. For this
workload, `InsertAll` was 4.58× faster than the loop.

In-memory SQLite shows cask's own cost. On PostgreSQL 16 in a local
container, network round trips dominate. The table row has eight columns,
including an optional column, a version and two timestamps. Medians are from
8 samples. Run `make bench-pg` to repeat it.

| Operation | Handwritten SQL | cask |
| --- | ---: | ---: |
| Get one row | 70.7 µs | 71.2 µs |
| Find 100 rows with a filter | 184.6 µs | 172.7 µs |
| Update one field with a version check | 541.5 µs | 555.9 µs |
| Insert one row | 545.0 µs | 556.0 µs |
| Insert 1,000 rows | 8.97 ms | 10.70 ms |

`InsertAll` runs in a transaction and sets managed fields through reflection,
which accounts for most of its difference.

## Development

Run `make check` to verify the core, PostgreSQL, MySQL, caskvet and casktest modules. Run
`make integration` to test SQLite and disposable PostgreSQL 18.7 and
MySQL 8.4.13 containers, and casktest. In the Luminyra workspace the integration target
also runs a dove/outbox transaction contract on each database. Run
`make bench` for the SQLite benchmarks and `make bench-pg` for PostgreSQL.
