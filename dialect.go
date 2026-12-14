package cask

import (
	"errors"
	"strconv"
	"strings"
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

func (d Dialect) classifyError(err error) Class {
	if d.classify == nil {
		return Other
	}
	return d.classify(err)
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
