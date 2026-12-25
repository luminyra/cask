package cask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Migration is one migration file.
type Migration struct {
	Version  int64
	Name     string
	Checksum string // Hex SHA-256 of the original file.
	NoTx     bool   // The file starts with "-- cask:no-transaction".
}

type migrationScript struct {
	Migration
	text string
}

var migrationName = regexp.MustCompile(`^([0-9]+)_([a-z0-9_]+)\.sql$`)

// Migrations lists and checks files without touching a database.
func Migrations(files fs.FS) ([]Migration, error) {
	scripts, err := readMigrations(files)
	if err != nil {
		return nil, wrap("migrate", "", err)
	}
	list := make([]Migration, len(scripts))
	for i, script := range scripts {
		list[i] = script.Migration
	}
	return list, nil
}

func readMigrations(files fs.FS) ([]migrationScript, error) {
	if files == nil {
		return nil, classify(ErrInvalid, errors.New("nil migration filesystem"))
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, classify(ErrInvalid, err)
	}
	scripts := make([]migrationScript, 0, len(entries))
	seen := make(map[int64]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		match := migrationName.FindStringSubmatch(name)
		if match == nil {
			return nil, classify(ErrInvalid, fmt.Errorf("invalid migration filename %q", name))
		}
		v, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			return nil, classify(ErrInvalid, fmt.Errorf("%s: %w", name, err))
		}
		if existing, ok := seen[v]; ok {
			return nil, classify(ErrInvalid, fmt.Errorf("duplicate migration version %d in %s and %s", v, existing, name))
		}
		seen[v] = name
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, classify(ErrInvalid, err)
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, classify(ErrInvalid, fmt.Errorf("empty migration %s", name))
		}
		checksum := sha256.Sum256(data)
		text := string(data)
		first, _, _ := strings.Cut(text, "\n")
		m := Migration{Version: v, Name: name, Checksum: hex.EncodeToString(checksum[:]), NoTx: strings.TrimSuffix(first, "\r") == "-- cask:no-transaction"}
		scripts = append(scripts, migrationScript{m, text})
	}
	slices.SortFunc(scripts, func(a, b migrationScript) int {
		switch {
		case a.Version < b.Version:
			return -1
		case a.Version > b.Version:
			return 1
		default:
			return 0
		}
	})
	return scripts, nil
}

func (d Dialect) migrationsDDL() string {
	var columns string
	switch d.engine {
	case postgres:
		columns = "version BIGINT PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, started_at TIMESTAMPTZ NOT NULL, finished_at TIMESTAMPTZ"
	case mysql:
		columns = "version BIGINT PRIMARY KEY, name VARCHAR(255) NOT NULL, checksum CHAR(64) NOT NULL, started_at DATETIME(6) NOT NULL, finished_at DATETIME(6) NULL"
	case sqlite:
		columns = "version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, started_at TEXT NOT NULL, finished_at TEXT NULL"
	}
	return "CREATE TABLE IF NOT EXISTS cask_migrations (" + columns + ")"
}

type migrationRecord struct {
	version        int64
	name, checksum string
	finished       bool
}

// aheadWarned holds the sets of applied migrations newer than the files
// that Migrate has warned about, so a process warns once for each.
var aheadWarned sync.Map

const migrationHistory = "SELECT version, name, checksum, finished_at IS NOT NULL FROM cask_migrations ORDER BY version"

func (db *DB) pendingMigrations(ctx context.Context, q Querier, scripts []migrationScript) (_ []migrationScript, err error) {
	rows, err := q.QueryContext(ctx, migrationHistory)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
	}()
	var records []migrationRecord
	for rows.Next() {
		var r migrationRecord
		if err := rows.Scan(&r.version, &r.name, &r.checksum, &r.finished); err != nil {
			return nil, err
		}
		if !r.finished {
			return nil, classify(ErrDirty, fmt.Errorf("version %d (%s): inspect the schema, then set finished_at or remove the record from cask_migrations", r.version, r.name))
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	available := make(map[int64]migrationScript, len(scripts))
	applied := make(map[int64]bool, len(records))
	newest := int64(math.MinInt64)
	for _, script := range scripts {
		available[script.Version] = script
		newest = max(newest, script.Version)
	}
	var ahead []string
	for _, record := range records {
		got, exists := available[record.version]
		if !exists && record.version > newest && !db.strictMigrations {
			// A newer release applied it: this one is older, restarting
			// during a rolling deployment or rolled back.
			ahead = append(ahead, record.name)
			continue
		}
		if !exists {
			return nil, classify(ErrChecksum, fmt.Errorf("applied version %d (%s) is missing from the filesystem", record.version, record.name))
		}
		if got.Name != record.name {
			return nil, classify(ErrChecksum, fmt.Errorf("applied version %d (%s) was renamed to %s", record.version, record.name, got.Name))
		}
		if got.Checksum != record.checksum {
			return nil, classify(ErrChecksum, fmt.Errorf("applied version %d (%s) was modified", record.version, record.name))
		}
		applied[record.version] = true
	}
	var pending []migrationScript
	for _, script := range scripts {
		if applied[script.Version] {
			continue
		}
		if len(records) > 0 && script.Version < records[len(records)-1].version {
			return nil, classify(ErrOutOfOrder, fmt.Errorf("version %d (%s) precedes an applied migration", script.Version, script.Name))
		}
		pending = append(pending, script)
	}
	if len(ahead) != 0 {
		if _, warned := aheadWarned.LoadOrStore(strings.Join(ahead, "\x00"), true); !warned {
			slog.WarnContext(ctx, "cask: the database has migrations newer than the migration files", "cask.migrations", ahead)
		}
	}
	return pending, nil
}

// Migrate applies migration files that have not run yet. Call it on the
// primary outside an application transaction.
//
// An applied migration whose file is missing fails with ErrChecksum, unless
// its version is newer than every file, as when an older release restarts
// after a newer one migrated the database, or is rolled back to. Migrate
// then goes on, logging a warning the first time the process meets that set
// of migrations, or fails if Config.StrictMigrations is set.
func (db *DB) Migrate(ctx context.Context, files fs.FS) error {
	if db.TxOf(ctx) != nil {
		return wrap("migrate", "", classify(ErrInvalid, errors.New("migration inside application transaction")))
	}
	if db.onReplica(ctx) {
		return wrap("migrate", "", ErrReadOnly)
	}
	scripts, err := readMigrations(files)
	if err != nil {
		return wrap("migrate", "", err)
	}
	conn, err := db.pool.Conn(ctx)
	if err != nil {
		return wrap("migrate", "", err)
	}
	defer conn.Close()
	if db.dialect.engine == sqlite {
		for more := true; more; {
			more, err = db.migrateSQLiteStep(ctx, conn, scripts)
			if err != nil {
				return wrap("migrate", "", err)
			}
		}
		return nil
	}
	return wrap("migrate", "", db.migrateLocked(ctx, conn, scripts))
}

const migrationLockKey int64 = -5764036340135294143 // CRC-64/ECMA of "cask_migrate".

func (db *DB) migrateLocked(ctx context.Context, conn *sql.Conn, scripts []migrationScript) (err error) {
	unlocked := false
	defer func() {
		if !unlocked {
			// A failed or interrupted lock call can leave its server status ambiguous.
			discardMigrationConn(conn)
		}
	}()
	if err := db.migrationLock(ctx, conn, true); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if unlockErr := db.migrationLock(cleanup, conn, false); unlockErr != nil {
			err = errors.Join(err, unlockErr)
		} else {
			unlocked = true
		}
	}()
	if _, err := conn.ExecContext(ctx, db.dialect.migrationsDDL()); err != nil {
		return err
	}
	pending, err := db.pendingMigrations(ctx, conn, scripts)
	if err != nil {
		return err
	}
	for _, script := range pending {
		if err := db.migrateFile(ctx, conn, script); err != nil {
			return fmt.Errorf("%s: %w", script.Name, err)
		}
	}
	return nil
}

func (db *DB) migrationLock(ctx context.Context, conn *sql.Conn, acquire bool) (err error) {
	mysql := db.dialect.engine == mysql
	query := "SELECT pg_try_advisory_lock($1)"
	if mysql {
		query = "SELECT GET_LOCK('cask_migrate', ?)"
	}
	if !acquire {
		query = "SELECT pg_advisory_unlock($1)"
		if mysql {
			query = "SELECT RELEASE_LOCK('cask_migrate')"
		}
	}
	ctx, done := db.observe(ctx, Statement{Op: "lock", SQL: query})
	if done != nil {
		defer func() { done(err) }()
	}
	if !mysql && acquire {
		// A blocking SELECT holds a snapshot while waiting for the migrator,
		// which can itself be waiting for that snapshot in CREATE INDEX
		// CONCURRENTLY. End each statement before waiting on the client.
		poll := time.NewTicker(100 * time.Millisecond)
		defer poll.Stop()
		for {
			var locked bool
			if err := conn.QueryRowContext(ctx, query, migrationLockKey).Scan(&locked); err != nil || locked {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-poll.C:
			}
		}
	}
	var result sql.NullBool
	switch {
	case !mysql:
		err = conn.QueryRowContext(ctx, query, migrationLockKey).Scan(&result)
	case acquire:
		seconds := 600.0
		if deadline, ok := ctx.Deadline(); ok {
			seconds = math.Ceil(max(0, time.Until(deadline).Seconds()))
		}
		err = conn.QueryRowContext(ctx, query, seconds).Scan(&result)
	default:
		err = conn.QueryRowContext(ctx, query).Scan(&result)
	}
	if err == nil && (!result.Valid || !result.Bool) {
		err = errors.New("migration advisory lock did not succeed")
	}
	return err
}

func (db *DB) migrateFile(ctx context.Context, conn *sql.Conn, script migrationScript) (err error) {
	ctx, finish := db.observe(ctx, Statement{Op: "migrate", SQL: script.Name})
	if finish != nil {
		defer func() { finish(err) }()
	}
	if db.dialect.engine == mysql || script.NoTx {
		if err := db.markMigration(ctx, conn, script, false); err != nil {
			return err
		}
		return db.applyNonTransactional(ctx, conn, script)
	}
	tx, err := db.begin(ctx, conn.BeginTx, nil)
	if err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			db.rollback(ctx, tx)
		}
	}()
	if err := db.applyTransactional(ctx, tx, script); err != nil {
		return err
	}
	return db.end(ctx, "commit", func() error {
		finished = true
		return tx.Commit()
	})
}

func (db *DB) migrateSQLiteStep(ctx context.Context, conn *sql.Conn, scripts []migrationScript) (more bool, err error) {
	// A lock hook can panic after BEGIN completes but before returning here.
	active := true
	defer func() {
		if active {
			rolledBack := false
			defer func() {
				if !rolledBack {
					discardMigrationConn(conn)
				}
			}()
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			rolledBack = db.control(cleanup, conn, "rollback", "ROLLBACK") == nil
		}
	}()
	if err := db.control(ctx, conn, "lock", "BEGIN IMMEDIATE"); err != nil {
		active = false
		return false, err
	}
	commit := func() error {
		err := db.control(ctx, conn, "commit", "COMMIT")
		active = err != nil
		return err
	}
	if _, err := conn.ExecContext(ctx, db.dialect.migrationsDDL()); err != nil {
		return false, err
	}
	list, err := db.pendingMigrations(ctx, conn, scripts)
	if err != nil {
		return false, err
	}
	if len(list) == 0 {
		return false, commit()
	}
	script := list[0]
	statement, finish := db.observe(ctx, Statement{Op: "migrate", SQL: script.Name})
	if finish != nil {
		defer func() { finish(err) }()
	}
	if script.NoTx {
		if err := db.markMigration(statement, conn, script, false); err != nil {
			return false, err
		}
		if err := commit(); err != nil {
			return false, err
		}
		return true, db.applyNonTransactional(statement, conn, script)
	}
	if err := db.applyTransactional(statement, conn, script); err != nil {
		return false, fmt.Errorf("%s: %w", script.Name, err)
	}
	return true, commit()
}

func discardMigrationConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func (db *DB) control(ctx context.Context, conn *sql.Conn, op, query string) (err error) {
	ctx, done := db.observe(ctx, Statement{Op: op, SQL: query})
	if done != nil {
		defer func() { done(err) }()
	}
	_, err = conn.ExecContext(ctx, query)
	return err
}

func (db *DB) applyTransactional(ctx context.Context, q Querier, script migrationScript) error {
	if _, err := q.ExecContext(ctx, script.text); err != nil {
		return err
	}
	return db.markMigration(ctx, q, script, true)
}

func (db *DB) markMigration(ctx context.Context, q Querier, script migrationScript, complete bool) error {
	d := db.dialect
	var now any = db.timestamp()
	if d.engine == sqlite {
		now = now.(time.Time).Format(time.RFC3339Nano)
	}
	var finished any
	if complete {
		finished = now
	}
	query := "INSERT INTO cask_migrations (version, name, checksum, started_at, finished_at) VALUES (" +
		d.placeholder(1) + ", " + d.placeholder(2) + ", " + d.placeholder(3) + ", " + d.placeholder(4) + ", " + d.placeholder(5) + ")"
	_, err := q.ExecContext(ctx, query, script.Version, script.Name, script.Checksum, now, finished)
	return err
}

func (db *DB) applyNonTransactional(ctx context.Context, q Querier, script migrationScript) error {
	for _, statement := range splitMigration(db.dialect, script.text) {
		if _, err := q.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", script.Name, err)
		}
	}
	d := db.dialect
	var now any = db.timestamp()
	if d.engine == sqlite {
		now = now.(time.Time).Format(time.RFC3339Nano)
	}
	update := "UPDATE cask_migrations SET finished_at = " + d.placeholder(1) + " WHERE version = " + d.placeholder(2)
	_, err := q.ExecContext(ctx, update, now, script.Version)
	return err
}

func splitMigration(d Dialect, text string) []string {
	var out []string
	start := 0
	code := false
	_ = walkSQL(d, text, func(i int) (int, error) {
		if text[i] == ';' {
			if code {
				out = append(out, strings.TrimSpace(text[start:i]))
			}
			start, code = i+1, false
		} else if text[i] > ' ' {
			code = true
		}
		return i + 1, nil
	})
	if code {
		out = append(out, strings.TrimSpace(text[start:]))
	}
	return out
}
