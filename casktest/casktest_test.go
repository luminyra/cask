package casktest_test

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
)

const env = "POSTGRES_DSN"

var migrations = fstest.MapFS{"1_jobs.sql": {Data: []byte("CREATE TABLE jobs (id INTEGER PRIMARY KEY);")}}

func needsPostgres(t *testing.T) {
	t.Helper()
	if os.Getenv(env) == "" {
		t.Skip("set " + env + " or run make integration")
	}
}

// Each DB has a schema of its own, which is gone when its test has ended.
func TestOpen(t *testing.T) {
	needsPostgres(t)
	var schemas []string
	for i := range 2 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			db, other := casktest.Open(t, env, migrations), casktest.Open(t, env, nil)
			if _, err := db.Exec(t.Context(), "INSERT INTO jobs (id) VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			if _, err := other.Exec(t.Context(), "SELECT id FROM jobs"); err == nil {
				t.Error("two schemas share a table")
			}
			for _, d := range []*cask.DB{db, other} {
				schema, err := d.Get[string](t.Context(), "SELECT current_schema()")
				if err != nil {
					t.Fatal(err)
				}
				schemas = append(schemas, schema)
			}
		})
	}
	n, err := casktest.Open(t, env, nil).Get[int](t.Context(),
		"SELECT count(*) FROM information_schema.schemata WHERE schema_name IN (@schemas)", cask.Args{"schemas": schemas})
	if err != nil || n != 0 || len(schemas) != 4 {
		t.Errorf("%d of the schemas %v are left, %v", n, schemas, err)
	}
}

func TestOpenReportsMigration(t *testing.T) {
	needsPostgres(t)
	bad := fstest.MapFS{"1_bad.sql": {Data: []byte("CREATE TABEL jobs ();")}}
	if msg := failure(t, func(t testing.TB) { casktest.Open(t, env, bad) }); !strings.Contains(msg, "1_bad.sql") {
		t.Errorf("message %q", msg)
	}
}

func TestURLFails(t *testing.T) {
	for _, tc := range []struct{ name, dsn, want string }{
		{"unset", "", "CASKTEST_URL is not set"},
		{"keywords", "host=localhost password=hunter2", "is not a URL"},
		{"syntax", "postgres://app:hunter2@db:port/app", "is not a URL"},
		{"refused", "postgres://app:hunter2@127.0.0.1:1/app", "create a schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CASKTEST_URL", tc.dsn)
			msg := failure(t, func(t testing.TB) { casktest.URL(t, "CASKTEST_URL") })
			if !strings.Contains(msg, tc.want) || strings.Contains(msg, "hunter2") {
				t.Errorf("message %q", msg)
			}
		})
	}
}

// failure runs fn with a test that fails without failing t, and returns the
// message of its Fatalf.
func failure(t *testing.T, fn func(testing.TB)) string {
	t.Helper()
	f := &fatal{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(f)
	}()
	<-done
	if f.msg == "" {
		t.Fatal("did not fail")
	}
	return f.msg
}

type fatal struct {
	testing.TB
	msg string
}

func (f *fatal) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
