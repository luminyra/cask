package casktest_test

import (
	"os"
	"testing"

	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
)

func ExampleOpen() {
	_ = func(t *testing.T) {
		db := casktest.Open(t, "SHOP_TEST_DATABASE_URL", os.DirFS("migrations"))
		if _, err := db.Exec(t.Context(), "INSERT INTO orders (id) VALUES (@id)", cask.Args{"id": 1}); err != nil {
			t.Fatal(err)
		}
	}
}

func ExampleURL() {
	_ = func(t *testing.T) {
		// The program under test opens its own pool, on a schema of its own.
		t.Setenv("DATABASE_URL", casktest.URL(t, "SHOP_TEST_DATABASE_URL"))
	}
}
