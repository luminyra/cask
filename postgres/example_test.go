package postgres_test

import (
	"database/sql"
	"fmt"

	"github.com/luminyra/cask/postgres"
)

func Example() {
	// Or cask.Open(postgres.Driver, cfg.Database, cask.Config{Dialect: cask.Postgres}).
	pool, err := sql.Open(postgres.Driver, "postgres://ann@localhost/shop")
	if err != nil {
		panic(err)
	}
	defer pool.Close()
	fmt.Println(pool.Stats().OpenConnections)
	// Output: 0
}
