package cask

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Class is how a dialect classifies a driver error.
type Class int

const (
	// Other is an error the dialect does not classify.
	Other Class = iota
	// Conflict is a unique or primary key violation.
	Conflict
	// Retryable is a serialization failure or deadlock, or a busy database.
	// The transaction may succeed if it is run again.
	Retryable
)

type engine uint8

const (
	postgres engine = iota + 1
	mysql
	sqlite
)

// Dialect holds the SQL differences between databases.
type Dialect struct {
	name     string
	engine   engine
	classify func(error) Class
}

var (
	// Postgres classifies driver errors exposing SQLState, such as pgx and lib/pq errors.
	Postgres = Dialect{"postgresql", postgres, classifyPostgres}
	// SQLite classifies driver errors exposing Code, such as modernc SQLite errors.
	SQLite = Dialect{"sqlite", sqlite, classifySQLite}
)

// MySQL returns the MySQL dialect with an error classifier. Most programs
// use the classified dialect from the cask/mysql module.
func MySQL(classify func(error) Class) Dialect { return Dialect{"mysql", mysql, classify} }

// Name returns postgresql, mysql or sqlite.
func (d Dialect) Name() string { return d.name }

// Is reports whether d and other are the same database, whatever their error
// classifiers, as in db.Dialect().Is(cask.Postgres). Every MySQL dialect is
// the same database, so mysql.Dialect.Is(cask.MySQL(nil)) is true. The zero
// Dialect is no database.
func (d Dialect) Is(other Dialect) bool { return d.engine != 0 && d.engine == other.engine }

// Rebind returns query with each ? placeholder turned into $1, $2 and so on
// for PostgreSQL, for SQL run on a transaction or pool directly rather than
// through cask's named parameters. A ? in a string literal, a quoted
// identifier, a dollar-quoted string or a comment is left alone. Write the
// PostgreSQL jsonb operators ?, ?| and ?& as jsonb_exists, jsonb_exists_any
// and jsonb_exists_all. MySQL and SQLite take ? as it is, so Rebind returns
// query unchanged for them.
func (d Dialect) Rebind(query string) string {
	if d.engine != postgres || !strings.Contains(query, "?") {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n, end := 0, 0
	_ = walkSQL(d, query, func(i int) (int, error) {
		if query[i] == '?' {
			n++
			b.WriteString(query[end:i])
			b.WriteString(d.placeholder(n))
			end = i + 1
		}
		return i + 1, nil
	})
	b.WriteString(query[end:])
	return b.String()
}

// Classify classifies a driver error, also one wrapped by cask or returned
// by a statement run on a *sql.Tx directly. PostgreSQL classifies errors
// with a SQLSTATE, as from pgx and lib/pq: 23505 is Conflict, and 40001 and
// 40P01 are Retryable. SQLite classifies errors with an extended result
// code, as from modernc.org/sqlite: SQLITE_CONSTRAINT_UNIQUE and
// SQLITE_CONSTRAINT_PRIMARYKEY are Conflict, and SQLITE_BUSY and
// SQLITE_LOCKED are Retryable. MySQL uses the classifier it was made with;
// the zero Dialect returns Other.
func (d Dialect) Classify(err error) Class {
	if d.classify == nil || err == nil {
		return Other
	}
	return d.classify(err)
}

// TimeArg returns t as a statement argument for a timestamp column in the
// layout that SQL owned by luminyra libraries uses: TIMESTAMPTZ on
// PostgreSQL and DATETIME on MySQL, which take t in UTC, and an INTEGER of
// Unix microseconds on SQLite. The zero time is NULL. Read such a column
// with ScanTime, or into a field of type Time. cask's Table maps time.Time fields with the driver's own
// encoding instead.
func (d Dialect) TimeArg(t time.Time) any {
	switch {
	case t.IsZero():
		return nil
	case d.engine == sqlite:
		return t.UnixMicro()
	}
	return t.UTC()
}

// ScanTime returns a scanner that stores a column written with
// Dialect.TimeArg in dst, in UTC. It accepts a time.Time and an integer of
// Unix microseconds, and stores the zero time for NULL.
func ScanTime(dst *time.Time) sql.Scanner { return timeScanner{dst} }

type timeScanner struct{ t *time.Time }

func (s timeScanner) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*s.t = time.Time{}
	case time.Time:
		*s.t = v.UTC()
	case int64:
		*s.t = time.UnixMicro(v).UTC()
	default:
		return fmt.Errorf("cask: cannot scan %T into a time", src)
	}
	return nil
}

// Time is a time.Time for a struct field that maps a timestamp column in the
// layout of [Dialect.TimeArg]: TIMESTAMPTZ on PostgreSQL, DATETIME on MySQL
// and an INTEGER of Unix microseconds on SQLite, with the zero time as NULL.
// One row struct so reads and writes the table on every database.
//
// Scan does what [ScanTime] does. As a parameter of a cask call, a Time is
// encoded for the DB's dialect. It is no driver.Valuer, since the encoding
// depends on the dialect: database/sql refuses it, so give SQL run outside
// cask Dialect.TimeArg instead.
type Time struct{ time.Time }

// Scan implements [sql.Scanner].
func (t *Time) Scan(src any) error { return timeScanner{&t.Time}.Scan(src) }

func (d Dialect) placeholder(n int) string {
	if d.engine == postgres {
		return "$" + strconv.Itoa(n)
	}
	return "?"
}

func (d Dialect) quote(name string) string {
	q := "`"
	if d.engine != mysql {
		q = "\""
	}
	return q + strings.ReplaceAll(name, q, q+q) + q
}

func (d Dialect) qualified(name string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(name, ".") {
		if b.Len() != 0 {
			b.WriteByte('.')
		}
		b.WriteString(d.quote(part))
	}
	return b.String()
}

func (d Dialect) parameterLimit() int {
	if d.engine == sqlite {
		return 32766
	}
	return 65535
}

func classifyPostgres(err error) Class {
	if state, ok := errors.AsType[interface {
		error
		SQLState() string
	}](err); ok {
		switch state.SQLState() {
		case "23505":
			return Conflict
		case "40001", "40P01":
			return Retryable
		}
	}
	return Other
}

func classifySQLite(err error) Class {
	if e, ok := errors.AsType[interface {
		error
		Code() int
	}](err); ok {
		code := e.Code()
		switch code {
		case 2067, 1555:
			return Conflict
		}
		switch code & 0xff {
		case 5, 6:
			return Retryable
		}
	}
	return Other
}
