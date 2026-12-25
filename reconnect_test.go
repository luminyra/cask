package cask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type stateError string

func (e stateError) Error() string    { return "SQLSTATE " + string(e) }
func (e stateError) SQLState() string { return string(e) }

// closedError is as pgconn's error of a connection that it has closed.
type closedError struct{}

func (closedError) Error() string     { return "conn closed" }
func (closedError) SafeToRetry() bool { return false }

// connectError is as that of cask/postgres.
type connectError struct{ error }

func (e connectError) Unwrap() error     { return e.error }
func (connectError) ConnectFailed() bool { return true }

// lossyServer hands out connections that it can lose, as pgx has them: the
// first use after that fails with the server's error, and only then does the
// driver know, unless it checks each before its use.
type lossyServer struct {
	mu        sync.Mutex
	epoch     int   // connections of earlier ones are lost
	loss      error // what they fail with
	down      error // refuses new connections
	flaky     bool  // new connections are lost too
	checked   bool  // the driver checks
	unsent    int   // so many statements fail before they are sent
	dials     int
	begins    int
	execs     int
	onBegin   func()
	commitErr error
}

type lossyConn struct {
	s     *lossyServer
	epoch int
	dead  bool
}

func (s *lossyServer) Driver() driver.Driver { return nil }
func (s *lossyServer) Connect(context.Context) (driver.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dials++
	if s.down != nil {
		return nil, s.down
	}
	return &lossyConn{s: s, epoch: s.epoch}, nil
}

func (s *lossyServer) restart(loss error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch++
	s.loss = loss
}

func (c *lossyConn) use() error {
	if c.dead {
		return driver.ErrBadConn
	}
	if c.epoch != c.s.epoch {
		c.dead = true
		return c.s.loss
	}
	return nil
}

func (c *lossyConn) ResetSession(context.Context) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.dead || c.s.checked && c.epoch != c.s.epoch {
		return driver.ErrBadConn
	}
	return nil
}
func (c *lossyConn) Ping(context.Context) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.use() != nil {
		return driver.ErrBadConn
	}
	return nil
}
func (*lossyConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected Prepare") }
func (*lossyConn) Close() error                        { return nil }
func (c *lossyConn) Begin() (driver.Tx, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.begins++
	if c.s.onBegin != nil {
		c.s.onBegin()
	}
	if c.s.flaky {
		c.dead = true
		return nil, c.s.loss
	}
	if err := c.use(); err != nil {
		return nil, err
	}
	return c, nil
}
func (c *lossyConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return driver.RowsAffected(1), c.send()
}
func (c *lossyConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return noRows{}, c.send()
}
func (c *lossyConn) send() error {
	c.s.execs++
	if c.s.unsent > 0 {
		c.s.unsent--
		return driver.ErrBadConn
	}
	return c.use()
}
func (c *lossyConn) Commit() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return errors.Join(c.use(), c.s.commitErr)
}
func (c *lossyConn) Rollback() error { return nil }

type noRows struct{}

func (noRows) Columns() []string         { return []string{"n"} }
func (noRows) Close() error              { return nil }
func (noRows) Next([]driver.Value) error { return io.EOF }

func lossyDB(t *testing.T, s *lossyServer, conns int) *DB {
	t.Helper()
	pool := sql.OpenDB(s)
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetMaxOpenConns(conns)
	pool.SetMaxIdleConns(conns)
	held := make([]*sql.Conn, conns)
	for i := range held {
		var err error
		if held[i], err = pool.Conn(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range held {
		_ = c.Close()
	}
	db, err := New(pool, Config{Dialect: Postgres})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

var errShutdown = stateError("57P01")

func TestBeginTakesAnotherConnection(t *testing.T) {
	for _, loss := range []error{
		errShutdown, stateError("57P02"), stateError("57P05"), stateError("08006"), closedError{},
		io.EOF, fmt.Errorf("receive: %w", io.ErrUnexpectedEOF),
		&net.OpError{Op: "read", Err: syscall.ECONNRESET}, &net.OpError{Op: "write", Err: syscall.EPIPE},
	} {
		s := &lossyServer{}
		db := lossyDB(t, s, 2)
		s.restart(loss)
		runs := 0
		if err := db.Tx(t.Context(), func(context.Context) error { runs++; return nil }); err != nil {
			t.Errorf("%v: %v", loss, err)
		}
		if runs != 1 || s.begins != 3 {
			t.Errorf("%v: %d runs, %d begins", loss, runs, s.begins)
		}
	}
}

// The hook sees one BEGIN, which took longer.
func TestBeginOnAnotherConnectionIsOneStatement(t *testing.T) {
	s := &lossyServer{}
	db := lossyDB(t, s, 2)
	var ops []string
	db.hook = func(ctx context.Context, st Statement) (context.Context, func(error)) {
		return ctx, func(err error) { ops = append(ops, fmt.Sprint(st.Op, " ", err)) }
	}
	s.restart(errShutdown)
	if err := db.Tx(t.Context(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ops); got != "[begin <nil> commit <nil>]" {
		t.Error(got)
	}
}

// Callers of a full pool hand each other the lost connections, and get
// ErrBadConn for them.
func TestTogetherAfterALoss(t *testing.T) {
	for range 100 {
		s := &lossyServer{checked: true}
		db := lossyDB(t, s, 20)
		s.restart(errShutdown)
		var wg sync.WaitGroup
		for range 60 {
			wg.Go(func() {
				if err := db.Tx(t.Context(), func(context.Context) error { return nil }); err != nil {
					t.Error("transaction:", err)
				}
			})
			wg.Go(func() {
				if _, err := db.Exec(t.Context(), "UPDATE t SET n = n + 1"); err != nil {
					t.Error("statement:", err)
				}
			})
		}
		wg.Wait()
	}
}

func TestBeginGivesUp(t *testing.T) {
	refused := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	t.Run("on another error", func(t *testing.T) {
		for _, failure := range []error{stateError("25006"), stateError("08P01"), stateError("40001x"), errors.New("no"), refused, &net.OpError{Op: "read", Err: context.DeadlineExceeded}} {
			s := &lossyServer{flaky: true, loss: failure}
			err := lossyDB(t, s, 1).Tx(t.Context(), func(context.Context) error { return nil })
			if !errors.Is(err, failure) || s.begins != 1 {
				t.Errorf("%v: %v after %d begins", failure, err, s.begins)
			}
		}
	})
	t.Run("when new connections are lost too", func(t *testing.T) {
		s := &lossyServer{flaky: true, loss: errShutdown}
		err := lossyDB(t, s, 10).Tx(t.Context(), func(context.Context) error { return nil })
		if !errors.Is(err, errShutdown) || s.begins != 3 {
			t.Errorf("%v after %d begins", err, s.begins)
		}
	})
	t.Run("after five seconds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &lossyServer{flaky: true, loss: errShutdown}
			db := lossyDB(t, s, 10)
			s.onBegin = func() { time.Sleep(6 * time.Second) }
			err := db.Tx(t.Context(), func(context.Context) error { return nil })
			// At 6 s, the first loss, and at 12.
			if !errors.Is(err, errShutdown) || s.begins != 2 {
				t.Errorf("%v after %d begins", err, s.begins)
			}
		})
	})
	t.Run("when the server is away", func(t *testing.T) {
		s := &lossyServer{}
		db := lossyDB(t, s, 1)
		s.restart(errShutdown)
		s.down, s.dials = refused, 0
		err := db.Tx(t.Context(), func(context.Context) error { return nil })
		if !errors.Is(err, syscall.ECONNREFUSED) || s.dials != 1 {
			t.Errorf("%v after %d begins, %d dials", err, s.begins, s.dials)
		}
	})
	// As behind a proxy that takes connections for a server that is away.
	t.Run("when the server hangs up at once", func(t *testing.T) {
		for err, dials := range map[error]int{connectError{io.EOF}: 1, io.EOF: 3} {
			s := &lossyServer{}
			db := lossyDB(t, s, 10)
			s.restart(driver.ErrBadConn)
			s.checked, s.down, s.dials = true, err, 0
			got := db.Tx(t.Context(), func(context.Context) error { return nil })
			if !errors.Is(got, io.EOF) || s.dials != dials {
				t.Errorf("%T: %v after %d dials", err, got, s.dials)
			}
		}
	})
	t.Run("when ctx ends", func(t *testing.T) {
		s := &lossyServer{}
		db := lossyDB(t, s, 10)
		s.restart(errShutdown)
		ctx, cancel := context.WithCancel(t.Context())
		s.onBegin = cancel
		if err := db.Tx(ctx, func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) || s.begins != 1 {
			t.Errorf("%v after %d begins", err, s.begins)
		}
	})
}

// A transaction whose connection is lost after its BEGIN never runs again.
func TestLostTransactionIsNotRepeated(t *testing.T) {
	for _, at := range []string{"statement", "commit", "commit answer"} {
		s := &lossyServer{}
		db := lossyDB(t, s, 10)
		runs := 0
		err := db.Tx(t.Context(), func(ctx context.Context) error {
			runs++
			if at == "statement" {
				s.restart(errShutdown)
			}
			if _, err := db.Exec(ctx, "UPDATE t SET n = n + 1"); err != nil {
				return err
			}
			switch at {
			case "commit":
				s.restart(errShutdown)
			case "commit answer":
				s.commitErr = io.ErrUnexpectedEOF
			}
			return nil
		})
		if err == nil || runs != 1 || s.begins != 1 || s.execs != 1 {
			t.Errorf("%s: %v after %d runs, %d begins, %d statements", at, err, runs, s.begins, s.execs)
		}
	}
}

// Nor does a statement outside a transaction, of which cask cannot tell
// whether it ran.
func TestLostStatementIsNotRepeated(t *testing.T) {
	s := &lossyServer{}
	db := lossyDB(t, s, 10)
	s.restart(errShutdown)
	if _, err := db.Exec(t.Context(), "UPDATE t SET n = n + 1"); !errors.Is(err, errShutdown) || s.execs != 1 {
		t.Errorf("%v after %d statements", err, s.execs)
	}
}

// One that the driver did not send is, also after database/sql gave up on it,
// which tries three times.
func TestUnsentStatementIsRepeated(t *testing.T) {
	calls := map[string]func(context.Context, *DB) error{
		"exec": func(ctx context.Context, db *DB) error {
			_, err := db.Exec(ctx, "UPDATE t SET n = n + 1")
			return err
		},
		"query": func(ctx context.Context, db *DB) error {
			_, err := db.List[int](ctx, "SELECT n FROM t")
			return err
		},
		"begin": func(ctx context.Context, db *DB) error {
			return db.Tx(ctx, func(context.Context) error { return nil })
		},
	}
	for name, call := range calls {
		s := &lossyServer{}
		db := lossyDB(t, s, 1)
		s.unsent = 8
		if name == "begin" {
			s.unsent, s.onBegin = 0, func() { s.flaky, s.loss = s.begins <= 8, driver.ErrBadConn }
		}
		if err := call(t.Context(), db); err != nil || s.execs+s.begins != 9 {
			t.Errorf("%s: %v after %d", name, err, s.execs+s.begins)
		}
		s.unsent = 100
		if name == "begin" {
			continue
		}
		s.execs = 0
		if err := call(t.Context(), db); !errors.Is(err, driver.ErrBadConn) || s.execs != 9 {
			t.Errorf("%s, never sent: %v after %d", name, err, s.execs)
		}
		s.execs = 0
		if err := db.Tx(t.Context(), func(ctx context.Context) error { return call(ctx, db) }); !errors.Is(err, driver.ErrBadConn) || s.execs != 1 {
			t.Errorf("%s in a transaction: %v after %d", name, err, s.execs)
		}
	}
}
