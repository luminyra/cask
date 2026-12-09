// Command caskvet reports calls in cask transaction callbacks that pass a
// context from outside the callback. Run it directly or through go vet:
//
//	go tool caskvet ./...
//	go vet -vettool=$(which caskvet) ./...
package main

import (
	"github.com/luminyra/cask/caskvet"
	"golang.org/x/tools/go/analysis/singlechecker"
)

func main() { singlechecker.Main(caskvet.Analyzer) }
