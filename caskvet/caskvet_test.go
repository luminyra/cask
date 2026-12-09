package caskvet_test

import (
	"testing"

	"github.com/luminyra/cask/caskvet"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), caskvet.Analyzer, "app")
}
