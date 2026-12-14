package caskvet_test

import (
	"fmt"

	"github.com/luminyra/cask/caskvet"
)

// ExampleAnalyzer shows the name under which the analyzer reports.
func ExampleAnalyzer() {
	fmt.Println(caskvet.Analyzer.Name)
	// Output: caskvet
}
