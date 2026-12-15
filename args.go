package cask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
	"uuid"

	"github.com/luminyra/memo"
)

// Args binds named parameters. The key "id" binds @id.
type Args map[string]any

// Fragment is SQL built by cask for a named parameter in handwritten SQL.
type Fragment interface{ fragment() }

type sqlFragment interface {
	Fragment
	appendSQL(*statementBuilder) error
}

type parameter struct {
	name       string
	start, end int
}

type queryPlan struct {
	params []parameter
	sql    string
	order  []string
}

type queryKey struct {
	engine engine
	text   string
}

var queries = newQueryCache()

func newQueryCache() *memo.Cache[queryKey, *queryPlan] {
	return mustPlanCache(memo.Config[queryKey, *queryPlan]{Capacity: 1024})
}

func mustPlanCache[K comparable, V any](cfg memo.Config[K, V]) *memo.Cache[K, V] {
	cache, err := memo.New(cfg)
	if err != nil {
		panic(err)
	}
	return cache
}

func planQuery(ctx context.Context, d Dialect, query string) (*queryPlan, error) {
	key := queryKey{d.engine, query}
	if p, found, _ := queries.Get(ctx, key); found {
		return p, nil
	}
	p, err := parseSQL(d, query)
	if err == nil {
		queries.Set(key, p)
	}
	return p, err
}

func parseSQL(d Dialect, query string) (*queryPlan, error) {
	plan := &queryPlan{sql: query}
	err := walkSQL(d, query, func(i int) (int, error) {
		c := query[i]
		if c == '@' && i+1 < len(query) && nameStart(query[i+1]) && (i == 0 || query[i-1] != '@') {
			end := i + 2
			for end < len(query) && nameByte(query[end]) {
				end++
			}
			plan.params = append(plan.params, parameter{query[i+1 : end], i, end})
			return end, nil
		}
		if positional(d.engine, query, i) {
			return i, classify(ErrInvalid, fmt.Errorf("positional parameter at byte %d, use @name", i))
		}
		return i + 1, nil
	})
	if err != nil {
		return nil, err
	}
	if len(plan.params) == 0 {
		return plan, nil
	}
	var b strings.Builder
	numbers := make(map[string]int)
	end := 0
	for _, p := range plan.params {
		b.WriteString(query[end:p.start])
		n := numbers[p.name]
		if n == 0 || d.engine != postgres {
			plan.order = append(plan.order, p.name)
			n = len(plan.order)
			numbers[p.name] = n
		}
		b.WriteString(d.placeholder(n))
		end = p.end
	}
	b.WriteString(query[end:])
	plan.sql = b.String()
	return plan, nil
}

func positional(d engine, s string, i int) bool {
	if s[i] == '?' {
		return d == mysql || d == sqlite
	}
	if i+1 == len(s) {
		return false
	}
	switch d {
	case postgres:
		return s[i] == '$' && s[i+1] >= '0' && s[i+1] <= '9'
	case sqlite:
		return (s[i] == ':' || s[i] == '$') && nameStart(s[i+1])
	}
	return false
}

// walkSQL visits bytes outside quoting and comments. A visitor may consume
// a token by returning the index of the next byte to visit.
func walkSQL(d Dialect, s string, visit func(int) (int, error)) error {
	for i := 0; i < len(s); {
		if end := skipSQL(d.engine, s, i); end != i {
			i = end
			continue
		}
		end, err := visit(i)
		if err != nil {
			return err
		}
		i = end
	}
	return nil
}

func skipSQL(d engine, s string, start int) int {
	switch s[start] {
	case '\'', '"':
		return quotedEnd(s, start, s[start], d == mysql, true)
	case '`':
		if d != postgres {
			return quotedEnd(s, start, '`', false, true)
		}
	case '[':
		if d == sqlite {
			return quotedEnd(s, start, ']', false, false)
		}
	case 'e', 'E':
		if d == postgres && start+1 < len(s) && s[start+1] == '\'' &&
			(start == 0 || !postgresIdentifierByte(s[start-1])) {
			return quotedEnd(s, start+1, '\'', true, true)
		}
	case '-':
		if strings.HasPrefix(s[start:], "--") &&
			(d != mysql || start+2 == len(s) || s[start+2] <= ' ') {
			return lineEnd(s, start+2)
		}
	case '#':
		if d == mysql {
			return lineEnd(s, start+1)
		}
	case '/':
		if strings.HasPrefix(s[start:], "/*") {
			return commentEnd(s, start+2, d == postgres)
		}
	case '$':
		if d == postgres && (start == 0 || !postgresIdentifierByte(s[start-1])) {
			return dollarEnd(s, start)
		}
	}
	return start
}

func postgresIdentifierByte(c byte) bool { return nameByte(c) || c == '$' || c >= 0x80 }

func quotedEnd(s string, start int, quote byte, slash, doubled bool) int {
	for i := start + 1; i < len(s); i++ {
		switch {
		case slash && s[i] == '\\':
			i++
		case s[i] == quote:
			if !doubled || i+1 == len(s) || s[i+1] != quote {
				return i + 1
			}
			i++
		}
	}
	return len(s)
}

func lineEnd(s string, start int) int {
	if end := strings.IndexAny(s[start:], "\r\n"); end >= 0 {
		return start + end
	}
	return len(s)
}

func commentEnd(s string, start int, nested bool) int {
	depth := 1
	for i := start; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "*/":
			depth--
			if depth == 0 {
				return i + 2
			}
			i++
		case "/*":
			if nested {
				depth++
				i++
			}
		}
	}
	return len(s)
}

func dollarEnd(s string, start int) int {
	i := start + 1
	if i < len(s) && (nameStart(s[i]) || s[i] >= 0x80) {
		for i++; i < len(s) && (nameByte(s[i]) || s[i] >= 0x80); i++ {
		}
	}
	if i == len(s) || s[i] != '$' {
		return start
	}
	tag := s[start : i+1]
	if end := strings.Index(s[i+1:], tag); end >= 0 {
		return i + 1 + end + len(tag)
	}
	return len(s)
}

type statementBuilder struct {
	strings.Builder
	dialect Dialect
	values  []any
}

func (b *statementBuilder) bind(value any) {
	b.values = append(b.values, value)
	b.WriteString(b.dialect.placeholder(len(b.values)))
}

func bindSQL(ctx context.Context, d Dialect, sql string, sources []any) (string, []any, error) {
	plan, err := planQuery(ctx, d, sql)
	if err != nil {
		return "", nil, err
	}
	values, err := mergeArgs(sources)
	if err != nil {
		return "", nil, err
	}
	if len(plan.order) == 0 {
		return plan.sql, nil, nil
	}
	bound := make([]any, len(plan.order))
	for i, name := range plan.order {
		value, ok := values[name]
		if !ok {
			return "", nil, classify(ErrInvalid, fmt.Errorf("missing parameter @%s", name))
		}
		if _, ok := value.(sqlFragment); ok || expandValue(value).IsValid() {
			return bindExpanded(d, sql, plan, values)
		}
		bound[i] = value
	}
	return plan.sql, bound, nil
}

func bindExpanded(d Dialect, sql string, plan *queryPlan, values Args) (string, []any, error) {
	b := statementBuilder{dialect: d}
	reused := make(map[string]string)
	end := 0
	for _, p := range plan.params {
		b.WriteString(sql[end:p.start])
		end = p.end
		if part, ok := reused[p.name]; ok {
			b.WriteString(part)
			continue
		}
		value, ok := values[p.name]
		if !ok {
			return "", nil, classify(ErrInvalid, fmt.Errorf("missing parameter @%s", p.name))
		}
		start := b.Len()
		if fragment, ok := value.(sqlFragment); ok {
			if err := fragment.appendSQL(&b); err != nil {
				return "", nil, err
			}
		} else if list := expandValue(value); list.IsValid() {
			if list.Len() == 0 {
				return "", nil, classify(ErrInvalid, fmt.Errorf("empty parameter @%s", p.name))
			}
			for i := range list.Len() {
				if i != 0 {
					b.WriteString(", ")
				}
				b.bind(list.Index(i).Interface())
			}
		} else {
			b.bind(value)
		}
		if d.engine == postgres {
			reused[p.name] = b.String()[start:]
		}
	}
	b.WriteString(sql[end:])
	return b.String(), b.values, nil
}

func expandValue(value any) reflect.Value {
	switch value.(type) {
	case nil, driver.Valuer, uuid.UUID:
		return reflect.Value{}
	}
	v := reflect.ValueOf(value)
	if (v.Kind() == reflect.Slice || v.Kind() == reflect.Array) && v.Type().Elem().Kind() != reflect.Uint8 {
		return v
	}
	return reflect.Value{}
}

func mergeArgs(sources []any) (Args, error) {
	switch len(sources) {
	case 0:
		return nil, nil
	case 1:
		if values, ok := sources[0].(Args); ok {
			return values, nil
		}
	}
	values := make(Args)
	put := func(name string, value any) error {
		if _, exists := values[name]; exists {
			return classify(ErrInvalid, fmt.Errorf("duplicate parameter @%s", name))
		}
		values[name] = value
		return nil
	}
	for _, source := range sources {
		switch source := source.(type) {
		case Args:
			for name, value := range source {
				if err := put(name, value); err != nil {
					return nil, err
				}
			}
		case sql.NamedArg:
			if err := put(source.Name, source.Value); err != nil {
				return nil, err
			}
		default:
			v := reflect.ValueOf(source)
			if v.Kind() == reflect.Pointer {
				v = v.Elem()
			}
			if v.Kind() != reflect.Struct || isScalar(v.Type()) {
				return nil, classify(ErrInvalid, fmt.Errorf("invalid argument source %T", source))
			}
			columns := make(map[string]bool)
			err := walkFields(v.Type(), nil, func(f reflect.StructField, name string, _ []string, path []int) error {
				if rowStruct(f.Type) {
					return classify(ErrInvalid, fmt.Errorf("%s.%s: nested parameter struct", v.Type(), f.Name))
				}
				key := asciiLower(name)
				if columns[key] {
					return classify(ErrInvalid, fmt.Errorf("duplicate parameter column %q", name))
				}
				columns[key] = true
				return put(name, v.FieldByIndex(path).Interface())
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return values, nil
}
