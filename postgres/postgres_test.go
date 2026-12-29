package postgres_test

import (
	"crypto/tls"
	"database/sql"
	"encoding/pem"
	"errors"
	"io/fs"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/postgres"
)

func TestMigratePoolInvalidInput(t *testing.T) {
	ctx := t.Context()
	if err := postgres.MigratePool(ctx, nil, nil); !errors.Is(err, cask.ErrInvalid) {
		t.Fatalf("nil pool: %v", err)
	}
	pool, err := pgxpool.New(ctx, "postgres://ann@127.0.0.1:1/shop?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := postgres.MigratePool(ctx, pool, nil); !errors.Is(err, cask.ErrInvalid) {
		t.Fatalf("nil filesystem: %v", err)
	}
}

func TestMigratePoolDiscard(t *testing.T) {
	// The server returns no row for the lock query. Even though it remains
	// connected and idle, the session is unsafe to borrow again.
	s, _ := start(t, nil)
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, "postgres://ann:x@"+s.Addr().String()+"/shop?sslmode=disable&pool_max_conns=1&default_query_exec_mode=simple_protocol")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	files := fstest.MapFS{"001_shop.sql": {Data: []byte("CREATE TABLE shop(id bigint)")}}
	for range 2 {
		if err := postgres.MigratePool(ctx, pool, files); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("missing lock result: %v", err)
		}
	}
	if got := len(s.seen()); got != 2 {
		t.Fatalf("got %d sessions, want 2", got)
	}
	pool.Close()
	if err := postgres.MigratePool(ctx, pool, files); err == nil {
		t.Fatal("migration on a closed pool succeeded")
	}
}

// server speaks as much of PostgreSQL's protocol as a pool needs.
type server struct {
	net.Listener
	tls *tls.Config

	mu       sync.Mutex
	sessions []*session // in the order of their beginning
}

type session struct {
	mu      sync.Mutex
	conn    net.Conn
	b       *pgproto3.Backend
	queries []string

	password string
}

func start(t *testing.T, cfg *tls.Config) (*server, *sql.DB) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{Listener: l, tls: cfg}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	mode := "disable"
	if cfg != nil {
		mode = "require"
	}
	pool, err := sql.Open(postgres.Driver, "postgres://ann:x@"+l.Addr().String()+"/shop?sslmode="+mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return s, pool
}

func (s *server) serve(c net.Conn) {
	b := pgproto3.NewBackend(c, c)
	m, err := b.ReceiveStartupMessage()
	if _, ok := m.(*pgproto3.SSLRequest); ok {
		if _, err := c.Write([]byte("S")); err != nil {
			return
		}
		c = tls.Server(c, s.tls)
		b = pgproto3.NewBackend(c, c)
		_, err = b.ReceiveStartupMessage()
	}
	if err != nil {
		return
	}
	b.Send(&pgproto3.AuthenticationCleartextPassword{})
	if b.Flush() != nil || b.SetAuthType(pgproto3.AuthTypeCleartextPassword) != nil {
		return
	}
	m, err = b.Receive()
	if err != nil {
		return
	}
	v := &session{conn: c, b: b}
	if p, ok := m.(*pgproto3.PasswordMessage); ok {
		v.password = p.Password
	}
	s.mu.Lock()
	s.sessions = append(s.sessions, v)
	s.mu.Unlock()
	b.Send(&pgproto3.AuthenticationOk{})
	b.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	b.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if b.Flush() != nil {
		return
	}
	for {
		m, err := b.Receive()
		if err != nil {
			return
		}
		q, ok := m.(*pgproto3.Query)
		if !ok {
			return
		}
		v.mu.Lock()
		v.queries = append(v.queries, q.String)
		b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
		b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		err = b.Flush()
		v.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// say sends a message that nobody asked for, and hangs up if last.
func (v *session) say(t *testing.T, last bool, m pgproto3.BackendMessage) {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.b.Send(m)
	if err := v.b.Flush(); err != nil {
		t.Error(err)
	}
	if last {
		_ = v.conn.Close()
	}
}

// seen returns the statements of each session.
func (s *server) seen() (all [][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.sessions {
		v.mu.Lock()
		all = append(all, slices.Clone(v.queries))
		v.mu.Unlock()
	}
	return all
}

func equal(got [][]string, want ...[]string) bool {
	return slices.EqualFunc(got, want, slices.Equal)
}

func query(t *testing.T, pool *sql.DB, q string) {
	t.Helper()
	if _, err := pool.ExecContext(t.Context(), q); err != nil {
		t.Errorf("%s: %v", q, err)
	}
}

// arrives waits until what the server sent is in the pooled connection's
// socket, without reading it or using the connection.
func arrives(t *testing.T, pool *sql.DB) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	if n := pool.Stats().Idle; n != 1 {
		t.Fatalf("%d idle connections", n)
	}
}

const ping = "-- ping"

// warm uses a connection twice, for pgx pings each when it is first used
// again. After that it trusts the connection for a second.
func warm(t *testing.T, pool *sql.DB) {
	t.Helper()
	query(t, pool, "one")
	query(t, pool, "again")
}

var warmed = []string{"one", ping, "again"}

func TestLostConnections(t *testing.T) {
	https := httptest.NewUnstartedServer(nil)
	https.StartTLS()
	defer https.Close()
	for name, cfg := range map[string]*tls.Config{"plain": nil, "TLS": {Certificates: https.TLS.Certificates}} {
		t.Run(name, func(t *testing.T) {
			t.Run("a good one is used without a ping", func(t *testing.T) {
				s, pool := start(t, cfg)
				warm(t, pool)
				query(t, pool, "two")
				if got := s.seen(); !equal(got, append(warmed, "two")) {
					t.Errorf("sessions %q", got)
				}
			})
			t.Run("one that the server ended is not", func(t *testing.T) {
				s, pool := start(t, cfg)
				warm(t, pool)
				s.sessions[0].say(t, true, &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "57P01", Message: "terminating connection due to administrator command"})
				arrives(t, pool)
				query(t, pool, "two")
				if got := s.seen(); !equal(got, warmed, []string{"two"}) {
					t.Errorf("sessions %q", got)
				}
			})
			t.Run("one that was not used for a second is pinged", func(t *testing.T) {
				s, pool := start(t, cfg)
				warm(t, pool)
				time.Sleep(1100 * time.Millisecond)
				query(t, pool, "two")
				if got := s.seen(); !equal(got, append(warmed, ping, "two")) {
					t.Errorf("sessions %q", got)
				}
			})
			t.Run("one with a notice is, after a ping", func(t *testing.T) {
				s, pool := start(t, cfg)
				warm(t, pool)
				s.sessions[0].say(t, false, &pgproto3.NoticeResponse{Severity: "NOTICE", Message: "hello"})
				arrives(t, pool)
				query(t, pool, "two")
				query(t, pool, "three")
				if got := s.seen(); !equal(got, append(warmed, ping, "two", "three")) {
					t.Errorf("sessions %q", got)
				}
			})
		})
	}
}

func TestOpen(t *testing.T) {
	if _, err := sql.Open(postgres.Driver, "postgres://ann@db:port/shop"); err == nil {
		t.Error("a URL with no number for its port was taken")
	}
	s, pool := start(t, nil)
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(c any) error {
		if _, ok := c.(*stdlib.Conn); !ok {
			return errors.New("not pgx's connection")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	// Those who open connections past a pool.
	d := pool.Driver()
	c, err := d.Open("postgres://ann@" + s.Addr().String() + "/shop?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if _, err := d.Open("postgres://ann@db:port/shop"); err == nil {
		t.Error("a URL with no number for its port was taken")
	}
}

// Neither the text of an error nor what it wraps has anything of the DSN.
func TestErrorsHideTheDSN(t *testing.T) {
	hidden := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error quotes the DSN: %v", err)
		}
		if _, ok := errors.AsType[*pgconn.ParseConfigError](err); ok {
			t.Error("the error wraps pgx's, which has the DSN")
		}
	}
	for _, dsn := range []string{
		"host=db password = hunter2 port=x",
		"host=db password = 'hunter2' port=x",
		"host=db PASSWORD=hunter2 port=x",
		`host=db password=a\ hunter2 port=x`,
		"host=db password hunter2",
		"postgres://ann@db/shop?connect_timeout=hunter2",
	} {
		_, err := sql.Open(postgres.Driver, dsn)
		hidden(t, err)
		_, err = new(stdlib.Driver).Open(dsn)
		if err == nil || !strings.Contains(err.Error(), "hunter2") {
			t.Errorf("pgx hides it by itself in %q: %v", dsn, err)
		}
	}

	// The DSN is parsed anew for each connection, and then a file may be gone.
	tlsServer := httptest.NewTLSServer(nil)
	defer tlsServer.Close()
	file := filepath.Join(t.TempDir(), "hunter2.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw})
	if err := os.WriteFile(file, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := sql.Open(postgres.Driver, "host=127.0.0.1 port=1 user=ann password = hunter2 sslmode=verify-ca sslrootcert="+file)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	err = pool.PingContext(t.Context())
	hidden(t, err)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the error does not say that the file is gone: %v", err)
	}
}

// A server that is away, behind a proxy that takes connections all the same,
// is called once by each statement and BEGIN. The error tells cask.
func TestHangsUpAtOnce(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var calls atomic.Int64
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			calls.Add(1)
			_ = c.Close()
		}
	}()
	pool, err := sql.Open(postgres.Driver, "postgres://ann:x@"+l.Addr().String()+"/shop?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	_, err = pool.BeginTx(t.Context(), nil)
	failed, ok := errors.AsType[interface {
		error
		ConnectFailed() bool
	}](err)
	if !ok || !failed.ConnectFailed() || calls.Load() != 1 {
		t.Errorf("%v after %d calls", err, calls.Load())
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); !ok {
		t.Errorf("pgx's error is lost: %T", err)
	}
}

// The files that a URL names are read for each connection.
func TestNewPassword(t *testing.T) {
	s, _ := start(t, nil)
	host, port, err := net.SplitHostPort(s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "pgpass")
	write := func(password string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(host+":"+port+":*:*:"+password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("old")
	pool, err := sql.Open(postgres.Driver, "postgres://ann@"+s.Addr().String()+"/shop?sslmode=disable&passfile="+url.QueryEscape(file))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetMaxIdleConns(0) // a new connection each time
	query(t, pool, "one")
	write("new")
	query(t, pool, "two")
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := []string{s.sessions[0].password, s.sessions[1].password}; !slices.Equal(got, []string{"old", "new"}) {
		t.Errorf("passwords %q", got)
	}
}
