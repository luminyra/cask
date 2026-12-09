package cask

import (
	"errors"
	"log/slog"

	"github.com/luminyra/errs"
)

type sentinel struct {
	code, message string
	status        int
}

func (e sentinel) Error() string   { return e.message }
func (e sentinel) HTTPStatus() int { return e.status }
func (e sentinel) Is(target error) bool {
	other, ok := target.(sentinel)
	return ok && e.code == other.code
}

var (
	// ErrNotFound reports that no row matched.
	ErrNotFound error = sentinel{"CASK_NOT_FOUND", "row not found", 404}
	// ErrConflict reports a unique or primary key violation.
	ErrConflict error = sentinel{"CASK_CONFLICT", "unique constraint violation", 409}
	// ErrStale reports an optimistic locking conflict.
	ErrStale error = sentinel{"CASK_STALE", "row version has changed", 409}
	// ErrTooManyRows reports that a single-row query returned multiple rows.
	ErrTooManyRows error = sentinel{"CASK_TOO_MANY_ROWS", "query returned more than one row", 500}
	// ErrBadOrder reports an invalid sort specification.
	ErrBadOrder error = sentinel{"CASK_BAD_ORDER", "invalid order", 400}
	// ErrBadCursor reports an invalid or mismatched page cursor.
	ErrBadCursor error = sentinel{"CASK_BAD_CURSOR", "invalid page cursor", 400}
	// ErrEmptyFilter reports a bulk change without an active condition.
	ErrEmptyFilter error = sentinel{"CASK_EMPTY_FILTER", "filter has no active conditions", 400}
	// ErrReadOnly reports a write attempted in a replica context.
	ErrReadOnly error = sentinel{"CASK_READ_ONLY", "replica context is read-only", 500}
	// ErrInvalid reports invalid configuration or operation arguments.
	ErrInvalid error = sentinel{"CASK_INVALID", "invalid input", 500}
	// ErrAfterCommit reports a panicking callback after a successful commit.
	ErrAfterCommit error = sentinel{"CASK_AFTER_COMMIT", "after-commit callback panicked", 500}
	// ErrDirty reports an unfinished migration.
	ErrDirty error = sentinel{"CASK_DIRTY", "unfinished migration", 500}
	// ErrChecksum reports that an applied migration changed or disappeared.
	ErrChecksum error = sentinel{"CASK_CHECKSUM", "migration checksum mismatch", 500}
	// ErrOutOfOrder reports a pending migration older than an applied version.
	ErrOutOfOrder error = sentinel{"CASK_OUT_OF_ORDER", "migration is out of order", 500}
)

type classifiedError struct{ kind, cause error }

func (e classifiedError) Error() string   { return e.kind.Error() + ": " + e.cause.Error() }
func (e classifiedError) Unwrap() []error { return []error{e.kind, e.cause} }

func classify(kind, cause error) error {
	if cause == nil {
		return kind
	}
	return classifiedError{kind, cause}
}

func wrap(op, table string, cause error) error {
	if cause == nil {
		return nil
	}
	where := table
	attrs := make([]slog.Attr, 0, 3)
	attrs = append(attrs, slog.String("cask.op", op))
	if where == "" {
		where = "query"
	} else {
		attrs = append(attrs, slog.String("cask.table", table))
	}
	if kind, ok := errors.AsType[sentinel](cause); ok {
		attrs = append(attrs, errs.Code.Attr(kind.code))
	}
	return errs.Wrap(cause, "cask: "+where+": "+op, attrs...)
}
