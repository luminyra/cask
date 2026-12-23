package cask

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"
)

// Page is one page of rows. Next is empty on the last page.
type Page[T any] struct {
	Items []T
	Next  string
}

type encodedCursor struct {
	Fingerprint string           `json:"f"`
	Keys        []jsontext.Value `json:"k"`
}

// Page returns one page of matching rows and the cursor of the next page.
func (t *Table[T]) Page(ctx context.Context, filter any, opts ...FindOption) (Page[T], error) {
	s, err := selectOptions(opts)
	if err != nil {
		return Page[T]{}, wrap("page", t.name, err)
	}
	if s.limit == math.MaxInt {
		return Page[T]{}, wrap("page", t.name, classify(ErrInvalid, errors.New("page limit is too large")))
	}
	if !s.hasLimit {
		s.limit, s.hasLimit = 50, true
	}
	limit := s.limit
	if limit > 0 {
		s.limit++
	}

	order, err := t.sortOrder(s.order)
	if err != nil {
		return Page[T]{}, wrap("page", t.name, err)
	}
	if err := t.validateCursorOrder(order); err != nil {
		return Page[T]{}, wrap("page", t.name, err)
	}
	query, args, err := t.selectionSQL(ctx, filter, s, order)
	if err != nil {
		return Page[T]{}, wrap("page", t.name, err)
	}
	items, err := readList[T](t.db, ctx, t.stmt("page", query), args)
	if err != nil {
		return Page[T]{}, err
	}
	if len(items) <= limit {
		return Page[T]{Items: items}, nil
	}
	token, err := t.encodeCursor(&items[limit-1], order)
	if err != nil {
		return Page[T]{}, wrap("page", t.name, err)
	}
	return Page[T]{Items: items[:limit], Next: token}, nil
}

// validateCursorOrder rejects sort columns whose field type can hold NULL,
// whatever the rows hold: keyset conditions never match NULL, so a page
// would skip those rows or fail to encode its cursor.
func (t *Table[T]) validateCursorOrder(order []tableOrder) error {
	for _, term := range order {
		col := t.columns[term.index]
		if nullableType(col.typ) {
			return classify(ErrBadCursor, fmt.Errorf("nullable sort column %q", col.name))
		}
	}
	return nil
}

// nullableType reports a pointer, an fp.Option, a Time, or a driver.Valuer
// whose zero value is NULL, such as sql.NullString.
func nullableType(typ reflect.Type) bool {
	if typ.Kind() == reflect.Pointer || typ == reflect.TypeFor[Time]() {
		return true
	}
	if _, optional := optionElement(typ); optional {
		return true
	}
	if typ.Implements(valuerType) {
		value, err := reflect.Zero(typ).Interface().(driver.Valuer).Value()
		return err == nil && value == nil
	}
	return false
}

func (t *Table[T]) fingerprint(order []tableOrder) string {
	var signature strings.Builder
	signature.WriteString(t.name)
	for _, term := range order {
		signature.WriteByte(0)
		signature.WriteString(t.columns[term.index].name)
		if term.desc {
			signature.WriteByte('-')
		} else {
			signature.WriteByte('+')
		}
	}
	sum := sha256.Sum256([]byte(signature.String()))
	return hex.EncodeToString(sum[:8])
}

func (t *Table[T]) encodeCursor(row *T, order []tableOrder) (string, error) {
	v := reflect.ValueOf(row).Elem()
	token := encodedCursor{Fingerprint: t.fingerprint(order), Keys: make([]jsontext.Value, len(order))}
	for i, term := range order {
		key, err := json.Marshal(sortKey(t.field(v, term.index).Interface()))
		if err != nil {
			return "", classify(ErrBadCursor, err)
		}
		if string(key) == "null" {
			return "", classify(ErrBadCursor, fmt.Errorf("NULL in sort column %q", t.columns[term.index].name))
		}
		token.Keys[i] = key
	}
	key, err := json.Marshal(token)
	if err != nil {
		return "", classify(ErrBadCursor, err)
	}
	return base64.RawURLEncoding.EncodeToString(key), nil
}

func (t *Table[T]) decodeCursor(cursor string, order []tableOrder) ([]any, error) {
	if err := t.validateCursorOrder(order); err != nil {
		return nil, err
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return nil, classify(ErrBadCursor, err)
	}
	var token encodedCursor
	if err := json.Unmarshal(data, &token, json.RejectUnknownMembers(true)); err != nil {
		return nil, classify(ErrBadCursor, err)
	}
	if token.Fingerprint != t.fingerprint(order) || len(token.Keys) != len(order) {
		return nil, classify(ErrBadCursor, errors.New("cursor does not match ordering"))
	}
	values := make([]any, len(order))
	for i, term := range order {
		if string(token.Keys[i]) == "null" {
			return nil, classify(ErrBadCursor, errors.New("cursor key is NULL"))
		}
		p := reflect.New(t.columns[term.index].typ)
		target := p.Interface()
		if d, ok := target.(*time.Duration); ok {
			target = (*int64)(d)
		}
		if err := json.Unmarshal(token.Keys[i], target); err != nil {
			return nil, classify(ErrBadCursor, err)
		}
		values[i] = p.Elem().Interface()
	}
	return values, nil
}

// sortKey returns the value whose JSON stands for v in a cursor or batch
// key: a time.Duration, which json/v2 refuses, as its nanoseconds.
func sortKey(v any) any {
	if d, ok := v.(time.Duration); ok {
		return int64(d)
	}
	return v
}

// writeCursor writes the condition that selects the rows after values. With
// several sort columns it begins with a bound on the first, which the rest
// implies: a database starts an index scan from such a bound, but reads the
// index from its beginning when it sees only the OR.
func (t *Table[T]) writeCursor(b *statementBuilder, order []tableOrder, values []any) {
	b.WriteByte('(')
	bounded := len(order) > 1
	if bounded {
		b.WriteString(t.columns[order[0].index].sql)
		if order[0].desc {
			b.WriteString(" <= ")
		} else {
			b.WriteString(" >= ")
		}
		b.bind(values[0])
		b.WriteString(" AND (")
	}
	for i, term := range order {
		if i != 0 {
			b.WriteString(" OR ")
		}
		b.WriteByte('(')
		for j := range i {
			b.WriteString(t.columns[order[j].index].sql + " = ")
			b.bind(values[j])
			b.WriteString(" AND ")
		}
		b.WriteString(t.columns[term.index].sql)
		if term.desc {
			b.WriteString(" < ")
		} else {
			b.WriteString(" > ")
		}
		b.bind(values[i])
		b.WriteByte(')')
	}
	if bounded {
		b.WriteByte(')')
	}
	b.WriteByte(')')
}
