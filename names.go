package cask

import (
	"fmt"
	"reflect"
	"strings"
	"unicode"
)

func snakeCase(name string) string {
	letters := []rune(name)
	var b strings.Builder
	for i, c := range letters {
		if i > 0 && unicode.IsUpper(c) {
			prev := letters[i-1]
			plural := i+1 < len(letters) && letters[i+1] == 's' &&
				(i+2 == len(letters) || unicode.IsUpper(letters[i+2]))
			boundary := i+1 < len(letters) && unicode.IsLower(letters[i+1]) && !plural
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || unicode.IsUpper(prev) && boundary {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return b.String()
}

func columnTag(f reflect.StructField) (string, []string) {
	name, tail, options := strings.Cut(f.Tag.Get("db"), ",")
	if name == "" {
		name = snakeCase(f.Name)
	}
	if !options {
		return name, nil
	}
	return name, strings.Split(tail, ",")
}

func nameStart(c byte) bool {
	return c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func nameByte(c byte) bool { return nameStart(c) || c >= '0' && c <= '9' }

func identifier(s string) bool {
	if s == "" || !nameStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !nameByte(s[i]) {
			return false
		}
	}
	return true
}

// SplitName checks a table name, or a prefix of table names, that a library
// takes from its configuration and writes into SQL without quoting it. It
// returns the schema, or "" without one, and the name after it, which names
// indexes: PostgreSQL and SQLite create an index in its table's schema.
//
// A name is ASCII letters of either case, digits and underscores, does not
// start with a digit, and may follow one schema and a dot, as in
// "ops.jobs". Unquoted, "Jobs" and "jobs" are the same table to PostgreSQL
// and SQLite.
//
// limit is the most bytes the name after the schema may have; zero is no
// limit. PostgreSQL cuts identifiers to 63 bytes, so a library that appends
// up to 8 bytes, as in "_created", passes 55 to keep its names apart.
func SplitName(name string, limit int) (schema, base string, err error) {
	schema, base, qualified := strings.Cut(name, ".")
	if !qualified {
		schema, base = "", name
	}
	switch {
	case qualified && !identifier(schema) || !identifier(base):
		return "", "", classify(ErrInvalid, fmt.Errorf("name %q: want ASCII letters, digits and underscores, not starting with a digit, after at most one schema", name))
	case limit > 0 && len(base) > limit:
		return "", "", classify(ErrInvalid, fmt.Errorf("name %q is longer than %d bytes", name, limit))
	}
	return schema, base, nil
}

// walkFields flattens value embeddings. Named structs are left for the caller
// to validate or traverse using its own column naming rules.
func walkFields(typ reflect.Type, prefix []int, visit func(reflect.StructField, string, []string, []int) error) error {
	for f := range typ.Fields() {
		// Like encoding/json, promote the exported fields of an embedded
		// struct even when its type is unexported.
		if !f.IsExported() && !(f.Anonymous && embeddable(f.Type)) {
			continue
		}
		name, tags := columnTag(f)
		if name == "-" {
			continue
		}
		path := append(append([]int(nil), prefix...), f.Index...)
		if f.Anonymous && rowStruct(f.Type) {
			if f.Type.Kind() == reflect.Pointer {
				return classify(ErrInvalid, fmt.Errorf("%s.%s: embedded struct pointer", typ, f.Name))
			}
			if err := walkFields(f.Type, path, visit); err != nil {
				return err
			}
		} else if err := visit(f, name, tags, path); err != nil {
			return err
		}
	}
	return nil
}

// embeddable reports whether an embedded field of an unexported type has
// fields to promote.
func embeddable(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && rowStruct(t)
}

func asciiLower(s string) string {
	for i := range len(s) {
		if s[i] >= 'A' && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}
