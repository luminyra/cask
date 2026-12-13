package mysql_test

import (
	"fmt"

	driver "github.com/go-sql-driver/mysql"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/mysql"
)

func ExampleClassify() {
	err := &driver.MySQLError{Number: 1213, Message: "deadlock"}
	fmt.Println(mysql.Dialect.Name(), mysql.Classify(err) == cask.Retryable)
	// Output: mysql true
}

func ExampleDSN() {
	dsn, err := mysql.DSN(cask.PoolConfig{URL: "app@tcp(db:3306)/shop?parseTime=true", Password: "s3cret@1"})
	if err != nil {
		panic(err)
	}
	fmt.Println(dsn)
	// Output: app:s3cret@1@tcp(db:3306)/shop?parseTime=true
}
