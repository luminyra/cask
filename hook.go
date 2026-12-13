package cask

import "context"

// Hook observes a statement. It returns the context to run the statement
// with and a function called with the statement's error when it finishes.
// For begin, commit and rollback the returned context is not used: a
// transaction lives as long as the context passed to Tx, so a hook may
// bound or cancel its context in the finish function for every operation.
type Hook func(ctx context.Context, s Statement) (context.Context, func(error))

// Statement describes one database call made by cask.
type Statement struct {
	System string // postgresql, mysql or sqlite
	Op     string // operation name
	Table  string // set by Table methods
	SQL    string // rewritten SQL without bound values, or the migration name
	Rows   int    // rows sent in a batch
}
