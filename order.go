package cask

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
)

// FindOption adjusts Find, First, All and Page.
type FindOption interface{ findOption() }

type orderTerm struct {
	expr string
	desc bool
}

// Ordering is an ORDER BY list. It is a FindOption and can also expand in SQL.
type Ordering struct {
	terms []orderTerm
	err   error
}

func (Ordering) findOption() {}
func (Ordering) fragment()   {}

// Order parses spec, a comma-separated list of keys with "-" for descending
// order, such as "-created_at,name". Each key is also the column it sorts
// by; map keys to other expressions with Sorts. An empty spec requests no
// order: Table methods then sort by primary key. Supply a default with
// cmp.Or(spec, "-created_at"). An invalid ordering fails the call that
// receives it; check it earlier with Err.
func Order(spec string, keys ...string) Ordering {
	return parseOrder(spec, keys, func(key string) (string, bool) {
		return key, slices.Contains(keys, key)
	})
}

// Sorts maps the keys a client may sort by to SQL expressions, for keys
// that differ from their columns. Declare it once and parse each request
// with Order:
//
//	var bookSorts = cask.Sorts{"title": "b.title", "author": "a.name"}
//	order := bookSorts.Order(cmp.Or(req.Sort, "title"))
//
// Expressions are trusted SQL. With Table methods each must name a column
// of the table.
type Sorts map[string]string

// Order is the package-level Order with the keys of s.
func (s Sorts) Order(spec string) Ordering {
	keys := slices.Sorted(maps.Keys(s))
	return parseOrder(spec, keys, func(key string) (string, bool) {
		expression, ok := s[key]
		return strings.TrimSpace(expression), ok
	})
}

func parseOrder(spec string, keys []string, lookup func(string) (string, bool)) Ordering {
	bad := func(reason string) Ordering {
		return Ordering{err: wrap("order", "", classify(ErrBadOrder, fmt.Errorf("%s, allowed keys: %s", reason, strings.Join(keys, ", "))))}
	}
	if len(keys) == 0 {
		return bad("no allowed keys")
	}
	for _, key := range keys {
		if key == "" || key[0] == '-' || strings.ContainsAny(key, ",= \t\n") {
			return bad(fmt.Sprintf("invalid key %q: a key has no direction, comma or spaces; map a key to an expression with Sorts", key))
		}
		if expression, _ := lookup(key); expression == "" {
			return bad(fmt.Sprintf("empty expression for key %q", key))
		}
	}
	var order Ordering
	if strings.TrimSpace(spec) == "" {
		return order
	}
	seen := make(map[string]bool)
	for term := range strings.SplitSeq(spec, ",") {
		key, desc := strings.CutPrefix(strings.TrimSpace(term), "-")
		key = strings.TrimSpace(key)
		expression, ok := lookup(key)
		if !ok || seen[key] {
			return bad(fmt.Sprintf("unknown or repeated key %q", key))
		}
		seen[key] = true
		order.terms = append(order.terms, orderTerm{expression, desc})
	}
	return order
}

// Err reports an invalid ordering, which wraps ErrBadOrder. It is only
// needed to reject a request before querying: the call that receives the
// Ordering fails with the same error.
func (o Ordering) Err() error { return o.err }

func (o Ordering) appendSQL(b *statementBuilder) error {
	if o.err != nil {
		return o.err
	}
	if len(o.terms) == 0 {
		return classify(ErrBadOrder, errors.New("empty ordering in SQL, supply a default spec with cmp.Or"))
	}
	for i, term := range o.terms {
		if i != 0 {
			b.WriteString(", ")
		}
		writeOrder(b, term.expr, term.desc)
	}
	return nil
}

func writeOrder(b *statementBuilder, expr string, desc bool) {
	b.WriteString(expr)
	if desc {
		b.WriteString(" DESC")
	} else {
		b.WriteString(" ASC")
	}
}

type optionKind uint8

const (
	limitOption optionKind = iota
	offsetOption
	afterOption
	lockOption
	skipOption
)

type findParam struct {
	kind   optionKind
	n      int
	cursor string
}

func (findParam) findOption() {}

// Limit caps the number of rows.
func Limit(n int) FindOption { return findParam{kind: limitOption, n: n} }

// Offset skips rows. It cannot be combined with After.
func Offset(n int) FindOption { return findParam{kind: offsetOption, n: n} }

// After continues from a cursor returned in Page.Next. An empty cursor
// starts at the first page, so a request's cursor can be passed unchanged.
func After(cursor string) FindOption { return findParam{kind: afterOption, cursor: cursor} }

// ForUpdate locks the selected rows until the transaction ends.
func ForUpdate() FindOption { return findParam{kind: lockOption} }

// SkipLocked is ForUpdate that skips rows locked by other transactions.
func SkipLocked() FindOption { return findParam{kind: skipOption} }

type selection struct {
	order               Ordering
	limit, offset       int
	hasLimit, hasOffset bool
	cursor              string
	hasAfter            bool
	lock, skip          bool
}

func selectOptions(opts []FindOption) (selection, error) {
	var s selection
	for _, opt := range opts {
		switch v := opt.(type) {
		case Ordering:
			if v.err != nil {
				return s, v.err
			}
			s.order = v
		case findParam:
			switch v.kind {
			case limitOption, offsetOption:
				if v.n < 0 {
					return s, classify(ErrInvalid, errors.New("negative limit or offset"))
				}
				if v.kind == limitOption {
					s.limit, s.hasLimit = v.n, true
				} else {
					s.offset, s.hasOffset = v.n, true
				}
			case afterOption:
				s.cursor, s.hasAfter = v.cursor, v.cursor != ""
			case lockOption:
				s.lock = true
			case skipOption:
				s.lock, s.skip = true, true
			}
		default:
			return s, classify(ErrInvalid, errors.New("invalid find option"))
		}
	}
	if s.hasOffset && s.hasAfter {
		return s, classify(ErrInvalid, errors.New("After cannot be combined with Offset"))
	}
	return s, nil
}

type tableOrder struct {
	index int
	desc  bool
}

func (t *Table[T]) sortOrder(o Ordering) ([]tableOrder, error) {
	order := make([]tableOrder, 0, len(o.terms)+len(t.pk))
	seen := make(map[int]bool)
	for _, term := range o.terms {
		i, ok := t.byName[asciiLower(term.expr)]
		if !ok || seen[i] {
			return nil, classify(ErrBadOrder, fmt.Errorf("table %s has no unique sort column %q", t.name, term.expr))
		}
		seen[i] = true
		order = append(order, tableOrder{i, term.desc})
	}
	for _, i := range t.pk {
		if !seen[i] {
			order = append(order, tableOrder{i, false})
		}
	}
	return order, nil
}

func (t *Table[T]) selectionSQL(ctx context.Context, filter any, s selection, order []tableOrder) (string, []any, error) {
	b := statementBuilder{dialect: t.db.dialect}
	if s.lock && t.db.TxOf(ctx) == nil {
		return "", nil, classify(ErrInvalid, errors.New("row locks require a transaction"))
	}
	b.WriteString(t.baseSQL)
	c, err := t.filter(&b, filter, " WHERE ")
	if err != nil {
		return "", nil, err
	}
	if s.hasAfter {
		keys, err := t.decodeCursor(s.cursor, order)
		if err != nil {
			return "", nil, err
		}
		if c == 0 {
			b.WriteString(" WHERE ")
		} else {
			b.WriteString(" AND ")
		}
		t.writeCursor(&b, order, keys)
	}
	b.WriteString(" ORDER BY ")
	for i, term := range order {
		if i != 0 {
			b.WriteString(", ")
		}
		writeOrder(&b, t.columns[term.index].sql, term.desc)
	}
	if s.hasLimit {
		b.WriteString(" LIMIT ")
		b.bind(s.limit)
	} else if s.hasOffset {
		switch b.dialect.engine {
		case sqlite:
			b.WriteString(" LIMIT -1")
		case mysql:
			b.WriteString(" LIMIT 18446744073709551615")
		}
	}
	if s.hasOffset {
		b.WriteString(" OFFSET ")
		b.bind(s.offset)
	}
	if s.lock && b.dialect.engine != sqlite {
		b.WriteString(" FOR UPDATE")
		if s.skip {
			b.WriteString(" SKIP LOCKED")
		}
	}
	return b.String(), b.values, nil
}

func (t *Table[T]) findSQL(ctx context.Context, filter any, opts []FindOption, first bool) (string, []any, error) {
	s, err := selectOptions(opts)
	if err != nil {
		return "", nil, err
	}
	if first {
		s.limit, s.hasLimit = 1, true
	}
	order, err := t.sortOrder(s.order)
	if err != nil {
		return "", nil, err
	}
	return t.selectionSQL(ctx, filter, s, order)
}

// Find returns the rows matching filter. The filter is a filter struct,
// Args of column values compared for equality, or nil for every row. In a
// filter struct a nil in slice leaves its condition out, while an empty one
// matches no row, as an empty slice in Args does.
func (t *Table[T]) Find(ctx context.Context, filter any, opts ...FindOption) ([]T, error) {
	query, args, err := t.findSQL(ctx, filter, opts, false)
	if err != nil {
		return nil, wrap("find", t.name, err)
	}
	return readList[T](t.db, ctx, t.stmt("find", query), args)
}

// First returns the first matching row, or ErrNotFound.
func (t *Table[T]) First(ctx context.Context, filter any, opts ...FindOption) (T, error) {
	query, args, err := t.findSQL(ctx, filter, opts, true)
	if err != nil {
		var zero T
		return zero, wrap("find", t.name, err)
	}
	return readOne[T](t.db, ctx, t.stmt("find", query), args, false)
}

// All streams the matching rows.
func (t *Table[T]) All(ctx context.Context, filter any, opts ...FindOption) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		query, args, err := t.findSQL(ctx, filter, opts, false)
		if err != nil {
			var zero T
			yield(zero, wrap("find", t.name, err))
			return
		}
		streamRows(t.db, ctx, t.stmt("find", query), args, yield)
	}
}
