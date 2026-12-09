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
