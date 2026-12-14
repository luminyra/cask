package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("CASKVET_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestWithTags(t *testing.T) {
	tests := []struct {
		args    []string
		goflags string
		want    string
		ok      bool
	}{
		{[]string{"./..."}, "-mod=mod", "-mod=mod", false},
		{[]string{"-tags=integration", "./..."}, "", "-tags=integration", true},
		{[]string{"--tags", "a,b", "./..."}, "-mod=mod", "-mod=mod -tags=a,b", true},
		{[]string{"-tags", "a b", "./..."}, "", "-tags=a,b", true},
		{[]string{"-c", "-tags", "./..."}, "", "", false},
		{[]string{"-json", "-c=2", "-tags=x", "-tags=y", "./..."}, "-tags=z", "-tags=z -tags=y", true},
		{[]string{"-tags="}, "-tags=z", "-tags=z -tags=", true},
		{[]string{"./...", "-tags=x"}, "", "", false},
		{[]string{"--", "-tags=x"}, "", "", false},
		{[]string{"-tags"}, "", "", false},
	}
	for _, tt := range tests {
		got, ok := withTags(tt.args, tt.goflags)
		if got != tt.want || ok != tt.ok {
			t.Errorf("withTags(%q, %q) = %q, %v; want %q, %v", tt.args, tt.goflags, got, ok, tt.want, tt.ok)
		}
	}
}

// TestBuildTags runs the command on a module whose only finding is in a file
// behind a build constraint.
func TestBuildTags(t *testing.T) {
	stub, err := os.ReadFile(filepath.Join("..", "..", "testdata", "src", "github.com", "luminyra", "cask", "cask.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":       "module app\n\ngo 1.27\n\nrequire github.com/luminyra/cask v0.0.0\n\nreplace github.com/luminyra/cask => ./cask\n",
		"cask/go.mod":  "module github.com/luminyra/cask\n\ngo 1.27\n",
		"cask/cask.go": string(stub),
		"app.go":       "package app\n",
		"integration.go": `//go:build integration

package app

import (
	"context"

	"github.com/luminyra/cask"
)

func save(ctx context.Context, db *cask.DB, users *cask.Table[struct{}]) error {
	return db.Tx(ctx, func(txCtx context.Context) error {
		return users.Insert(ctx, &struct{}{})
	})
}
`,
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name    string
		goflags string
		args    []string
		report  bool
	}{
		{"untagged", "", nil, false},
		{"tags flag", "", []string{"-tags=integration"}, true},
		{"separate tags value", "", []string{"-tags", "integration"}, true},
		{"GOFLAGS", "-tags=integration", nil, true},
		{"flag replaces GOFLAGS", "-tags=integration", []string{"-tags=other"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], append(tt.args, "./...")...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CASKVET_RUN_MAIN=1", "GOWORK=off", "GOPROXY=off", "GOFLAGS="+tt.goflags)
			out, err := cmd.CombinedOutput()
			reported := strings.Contains(string(out), "ctx is declared outside the transaction callback")
			if reported != tt.report {
				t.Fatalf("reported = %v, want %v; err = %v; output:\n%s", reported, tt.report, err, out)
			}
			if !tt.report && err != nil {
				t.Fatalf("err = %v; output:\n%s", err, out)
			}
		})
	}
}
