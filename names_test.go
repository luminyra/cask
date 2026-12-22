package cask

import (
	"errors"
	"strings"
	"testing"
)

func TestSplitName(t *testing.T) {
	for _, tc := range []struct {
		name         string
		limit        int
		schema, base string
	}{
		{"jobs", 0, "", "jobs"},
		{"_Jobs9", 6, "", "_Jobs9"},
		{"ops.jobs_", 5, "ops", "jobs_"}, // the limit is for the name alone
		{strings.Repeat("a", 200), 0, "", strings.Repeat("a", 200)},
	} {
		schema, base, err := SplitName(tc.name, tc.limit)
		if err != nil || schema != tc.schema || base != tc.base {
			t.Errorf("SplitName(%q, %d) = %q, %q, %v", tc.name, tc.limit, schema, base, err)
		}
	}
	for _, name := range []string{"", ".", ".jobs", "ops.", "a.b.c", "9jobs", "ops.9jobs", "my-jobs", "jobs; DROP", `"jobs"`, "größe", "jobs1234567"} {
		if schema, base, err := SplitName(name, 10); !errors.Is(err, ErrInvalid) || schema+base != "" {
			t.Errorf("SplitName(%q) = %q, %q, %v", name, schema, base, err)
		}
	}
}
