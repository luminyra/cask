// Command caskvet reports calls in cask transaction callbacks that pass a
// context from outside the callback. Run it directly or through go vet:
//
//	go tool caskvet ./...
//	go tool caskvet -tags=integration ./...
//	go vet -vettool=$(which caskvet) ./...
package main

import (
	"os"
	"strings"

	"github.com/luminyra/cask/caskvet"
	"golang.org/x/tools/go/analysis/singlechecker"
)

func main() {
	if goflags, ok := withTags(os.Args[1:], os.Getenv("GOFLAGS")); ok {
		os.Setenv("GOFLAGS", goflags)
	}
	singlechecker.Main(caskvet.Analyzer)
}

// valueFlags are the singlechecker flags that take a value, so a separate
// argument after them is their value and not a package pattern.
var valueFlags = map[string]bool{
	"c": true, "debug": true, "cpuprofile": true, "memprofile": true, "trace": true, "tags": true,
}

// withTags returns goflags with the -tags flag of args appended. The
// singlechecker driver accepts -tags but ignores it, and its package loader
// runs the go command, which reads build tags from GOFLAGS. A later -tags
// replaces an earlier one there, so the command line wins over GOFLAGS as it
// does for go build. It reports false when args has no -tags flag.
func withTags(args []string, goflags string) (string, bool) {
	var tags string
	found := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || len(arg) < 2 || arg[0] != '-' {
			break
		}
		name := strings.TrimPrefix(arg[1:], "-")
		name, value, hasValue := strings.Cut(name, "=")
		if !valueFlags[name] || hasValue {
			if name == "tags" {
				tags, found = value, true
			}
			continue
		}
		if i+1 < len(args) {
			i++
			if name == "tags" {
				tags, found = args[i], true
			}
		}
	}
	if !found {
		return goflags, false
	}
	// GOFLAGS separates flags by spaces, so the old space-separated tag
	// list is passed in its comma-separated form.
	flag := "-tags=" + strings.Join(strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' }), ",")
	if goflags = strings.TrimSpace(goflags); goflags != "" {
		return goflags + " " + flag, true
	}
	return flag, true
}
