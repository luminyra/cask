# Changelog

## [Unreleased]

Planned versions are `v0.1.0` for cask, `mysql/v0.1.0` for the MySQL
classifier module and `caskvet/v0.1.0` for the analyzer module.

### Added

- Typed raw SQL, strict row mappings, and JSON and nullable SQL values.
- Typed tables with CRUD, batch writes, upserts, structured or `Args` filters with `omitzero`, and cursor pagination.
- Context-based transactions, retries, post-commit callbacks and read-replica selection.
- Forward SQL migrations with advisory locks or SQLite write locking, checksums, and dirty records.
- PostgreSQL, SQLite, and MySQL dialects, with MySQL driver classification in the optional submodule.
- The `caskvet` analyzer, which reports calls in a transaction callback that pass a context from outside the callback.
