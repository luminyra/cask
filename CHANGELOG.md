# Changelog

## [Unreleased]

## [postgres 0.2.0] - 2026-12-30

Released as `postgres/v0.2.0`.

### Added

- Run migrations on an existing pgx pool with `MigratePool`. Discard connections if advisory lock cleanup fails.

## [0.8.2, casktest 0.1.1, mysql 0.2.4] - 2026-12-29

Released as `v0.8.2`, `casktest/v0.1.1`, `mysql/v0.2.4`.

### Dependencies

- [`cask`](https://github.com/luminyra/cask/compare/v0.8.1...v0.8.2) updates its Go module dependencies, including `memo v0.9.4`, `resil v0.8.1`, `veto v0.4.1`.
- [`casktest`](https://github.com/luminyra/cask/compare/casktest/v0.1.0...casktest/v0.1.1) updates its Go module dependencies, including `cask v0.8.1`.
- [`mysql`](https://github.com/luminyra/cask/compare/mysql/v0.2.3...mysql/v0.2.4) updates its Go module dependencies, including `cask v0.8.1`.

## [0.8.1, postgres 0.1.0] - 2026-12-27

Released as `v0.8.1`, `postgres/v0.1.0`.

### Fixed

- `Tx` begins on another connection when the pooled one is lost during its BEGIN, such as at a restart of the server: at most twice more, for up to five seconds. It does not when no connection could be made, as `cask/postgres` tells, nor when PgBouncer had none for too long. A transaction that loses its connection later still fails and never runs twice.
- A statement outside a transaction that never reached the server, for which database/sql returned `driver: bad connection`, is sent again, at most twice more. In a full pool after a restart, callers hand each other the lost connections.

### Added (postgres)

- The module `github.com/luminyra/cask/postgres` registers pgx's driver as `postgres.Driver`, with a check that pgx leaves out: a pooled connection that the server has closed is not used, also within a second of its last use. After a restart of PostgreSQL the first statements failed with `57P01` or `conn closed`, up to one for each pooled connection; outside a transaction they cannot be repeated, since the server may have run them. The check looks at the socket, without a round trip. To use it, import the module in place of `github.com/jackc/pgx/v5/stdlib` and open the pool with `postgres.Driver` in place of `"pgx"`.
- Errors of `postgres.Driver` about a connection string quote nothing of it. pgx's quote it with the password masked, but not in `password = secret`, with spaces around the `=`, nor in some other forms. They came from `sql.Open`, and from any query once a certificate that the string names was gone.

## [casktest 0.1.0, mysql 0.2.3] - 2026-12-23

Released as `casktest/v0.1.0`, `mysql/v0.2.3`.

### Added (casktest)

- The module `github.com/luminyra/cask/casktest` gives each integration test a PostgreSQL schema of its own, dropped when the test ends: `Open` returns a migrated DB, and `URL` a connection URL for a program that opens its own pool. The database comes from an environment variable that the caller names.

### Changed

- mysql requires cask v0.8.0.

## [0.8.0] - 2026-12-23

Released as `v0.8.0`.

### Added

- `cask.Time` maps a timestamp column in the layout of `Dialect.TimeArg` to a struct field: it scans a timestamp or an integer of Unix microseconds, with NULL as the zero time, and cask encodes it for the dialect as a query parameter, filter value or `Table` field. Libraries that keep times as integers on SQLite can read rows with `Get` and `List` instead of a loop over `sql.Rows`.
- `SplitName` checks a configured table name or prefix that a library writes into SQL without quoting, and returns its schema and the name after it. It accepts ASCII letters of either case, digits and underscores after at most one schema, up to a length the library gives.

### Changed

- `Page` and `After` begin the cursor condition with a bound on the first sort column, `created_at <= x AND (…)`. PostgreSQL and SQLite now start reading an index on the sort columns at the cursor; they read it from its beginning before, so a page took longer the further it was. The rows of each page are the same, and cursors from earlier versions stay valid. On a million rows, a page in the middle took 0.2 ms instead of 22 ms on PostgreSQL and 0.07 ms instead of 90 ms on SQLite. MySQL chooses the same plan as before.

### Fixed

- `Page` sorts by a `time.Duration` column. It failed with `ErrBadCursor` when there was a next page, because `encoding/json/v2` has no default form for a duration; the cursor now holds its nanoseconds. `InsertAll` and `UpsertAll` accept a `time.Duration` key for the same reason.

## [mysql 0.2.2] - 2026-12-20

Released as `mysql/v0.2.2`.

### Changed

- mysql requires cask v0.7.0, so MySQL users get the batch read-back fix for keys under a case-insensitive collation.

## [0.7.0] - 2026-12-20

Released as `v0.7.0`.

### Fixed

- `InsertAll` and `UpsertAll` no longer fail with "returned batch key did not match an input", rolling the whole transaction back, when the database returns a key spelled otherwise than the one written: PostgreSQL `CHAR(n)` pads it, and `citext`, SQLite `COLLATE NOCASE` or a MySQL case-insensitive collation keep the stored spelling on conflict. Such rows are read back by key, which the database compares under its own rules. On MySQL, and wherever `UpsertAll` reads rows back without RETURNING, those rows used to keep the created and version values of a new row silently; they now get the stored ones.
- A commit that fails because the context ended no longer repeats `cask: commit:` in the error message.

### Changed

- `UpdateWhere` fails with `ErrInvalid` when `set` names an updated column, instead of silently replacing the value with the current time.
- `Where` caches the compiled filter of a struct type, as `Table` filters do, instead of reflecting over it on every call; the PostgreSQL migration lock polls with one ticker.

## [caskvet 0.2.2, mysql 0.2.1] - 2026-12-19

Released as `caskvet/v0.2.2`, `mysql/v0.2.1`.

### Changed

- caskvet requires golang.org/x/tools v0.54.0; mysql requires cask v0.6.0.

## [0.6.0] - 2026-12-18

Released as `v0.6.0`.

### Added

- `Dialect.Rebind` numbers `?` placeholders as `$1`, `$2` and so on for PostgreSQL, skipping string literals, quoted identifiers, dollar-quoted strings and comments, and returns the query unchanged for MySQL and SQLite. Libraries that run their own SQL on `DB.TxOf` or `DB.Pool` no longer need a copy.
- `Dialect.Is` compares dialects by database, as in `db.Dialect().Is(cask.Postgres)`, instead of by `Name`. Every MySQL dialect is MySQL, whatever its classifier.
- `Dialect.Classify` exports the classification cask applies to driver errors: `Conflict` for a unique or primary key violation and `Retryable` for a serialization failure, deadlock or busy database. It works on raw driver errors from statements run outside cask and on errors cask wrapped.
- `Dialect.TimeArg` and `ScanTime` write and read a timestamp as `TIMESTAMPTZ` on PostgreSQL, `DATETIME` on MySQL and an `INTEGER` of Unix microseconds on SQLite, with the zero time as NULL, for tables that libraries such as book, tide and crew keep.

## [0.5.0] - 2026-12-16

Released as `v0.5.0`.

### Changed

- `PoolConfig` carries `toml` tags instead of `yaml` tags, so services load it from TOML files with `github.com/luminyra/codec/toml` and `conf`. The README examples use TOML.

## [0.4.1] - 2026-12-15

Released as `v0.4.1`.

- Poll the PostgreSQL migration lock without retaining a snapshot while waiting. This avoids a deadlock with concurrent index builds. Upgrade all migrators or start one at a time.

## [0.4.0] - 2026-12-15

Released as `v0.4.0`.

- Update recency on scan plan hits and fail fast on invalid plan cache configuration.

- Bound the scan plan cache and escape LIKE patterns independently of MySQL backslash settings.

- Byte-slice comparisons retain their predicate for empty and nil values.

## [caskvet 0.2.1] - 2026-12-15

Released as `caskvet/v0.2.1`.

### Fixed

- caskvet applies its `-tags` flag, as in `go tool caskvet -tags=integration ./...`. Before, the flag was accepted but ignored, so files behind build constraints were not checked unless the tags were set in `GOFLAGS`. Tags in `GOFLAGS` still apply, and `-tags` replaces them as it does for `go build`.

## [0.3.0] - 2026-12-14

Released as `v0.3.0`, `caskvet/v0.2.0` and `mysql/v0.2.0`.

### Added

- `PoolConfig` sizes a connection pool from configuration, with tags for conf and YAML, checks its settings with `Validate` and opens the pool with `OpenPool`, whose errors never quote the URL. `Password` keeps the password out of the URL; `OpenPool` adds it. A zero size or duration means the default that its tag gives, also when the configuration is written in code, and a negative one turns the limit off. `Validate` names each invalid setting with veto, so conf reports it under its own key, such as `database.max_idle_conns`.
- `Open` opens a pool from a `PoolConfig` and returns a DB that owns it, and `DB.Close` closes that pool. A DB from `New` still leaves its pools to the caller.
- `Config.StrictMigrations` restores the old `Migrate` check described below.
- `mysql.DSN` returns the go-sql-driver DSN of a `PoolConfig` with its `Password` set in it, so a MySQL password can come from a secret of its own; `OpenPool` adds a password only to a URL. Needs this cask release.

### Changed

- `Migrate` accepts applied migrations newer than every migration file, as when an older release restarts during a rolling deployment or is rolled back to, and logs a warning with `log/slog` naming them, once per process for each set of such migrations. It returned `ErrChecksum` before; set `Config.StrictMigrations` to keep that. An applied migration missing below the newest file is still `ErrChecksum`.
- `Page` rejects a sort field that can hold NULL, a pointer or a `driver.Valuer` whose zero value is NULL such as `sql.NullString`, with `ErrBadCursor` before the query, as it already did for `fp.Option`. Before, such a column could fail a first page with `ErrBadCursor` when its last row was NULL, or skip NULL rows without an error.
- A statement with more bound values than the dialect accepts, 32766 for SQLite and 65535 for PostgreSQL and MySQL, fails with `ErrInvalid` naming the count before it reaches the driver. This also applies to MySQL with `interpolateParams=true`, which cask cannot detect; the README gives workarounds.
- `OpenPool` and `Open` report a driver that is not registered as such, suggesting the missing import.
- Errors from operations without a table read `cask: open: ...` instead of `cask: query: open: ...`.
- caskvet also reports contexts from outside a transaction callback reached through a field, element or package variable, such as `s.ctx`, and through a method of an outside value that returns a context without taking one, such as `r.Context()`.
- An empty, non-nil `in` slice in a filter struct now matches no row, as an empty slice in `Args` already did, instead of leaving the condition out. `Find`, `First`, `Page`, `Count`, `Exists` and `Where` return nothing for it rather than every row the other conditions match. A nil slice, or a nil pointer to one, still leaves the condition out, and `omitzero` keeps treating only the nil slice as zero.

### Fixed

- Exported fields of an embedded struct whose type is unexported are now mapped to columns, as `encoding/json` promotes them. Before, the whole embedded struct was skipped without an error, so reads returned zero values and writes omitted its columns.
- `UpdateWhere` and `DeleteWhere` with a filter struct whose `in` slice is empty but non-nil no longer change every row the other conditions match; they change none.
- A transaction no longer begins with the context the hook returned for begin, so a hook that bounds each statement and cancels its context when the statement finishes no longer rolls back every transaction. The hook's context is not used for begin, commit or rollback.
- Where `UpsertAll` cannot use RETURNING, on MySQL or with a generated primary key, it reads auto, created and version fields back by conflict key in the same transaction. Before, rows that updated stored ones got the values of a new row, version 1 and the current time, so a later `Update` failed with `ErrStale`.

## [0.2.0] - 2026-12-09

Released as `v0.2.0`. `mysql/v0.1.0` and `caskvet/v0.1.0` are unchanged.

### Changed

- Sort keys that differ from their SQL are declared with `Sorts`, a map from key to expression, instead of `"key=expression"` entries. `Order` takes plain keys that are also the columns and rejects entries with `=`, commas or spaces.
- `OrderBy` is replaced by `Ordering.Err`, which reports an invalid ordering before the query when a handler wants to reject the request early.

## [0.1.0] - 2026-12-09

Released as `v0.1.0`, `mysql/v0.1.0` and `caskvet/v0.1.0`.

### Added

- Typed raw SQL, strict row mappings, and JSON and nullable SQL values.
- Typed tables with CRUD, batch writes, upserts, structured or `Args` filters with `omitzero`, and cursor pagination.
- Context-based transactions, retries, post-commit callbacks and read-replica selection.
- Forward SQL migrations with advisory locks or SQLite write locking, checksums, and dirty records.
- PostgreSQL, SQLite, and MySQL dialects, with MySQL driver classification in the optional submodule.
- The `caskvet` analyzer, which reports calls in a transaction callback that pass a context from outside the callback.
