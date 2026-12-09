# Changelog

## [Unreleased]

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
