package cask

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/luminyra/fp"
)

type condition struct {
	path      []int
	column    string
	operator  string
	useOption bool
	omitZero  bool
}

type filterPlan struct {
	conditions []condition
	err        error
}

type whereFragment struct{ filter any }

func (whereFragment) fragment() {}

// Where turns a filter struct or Args into a condition. Column names may
// be qualified, such as "u.status". With no active condition it expands to
// an always-true condition.
func Where(filter any) Fragment { return whereFragment{filter} }

// whereKey identifies a compiled Where filter: column quoting depends only
// on the engine.
type whereKey struct {
	typ    reflect.Type
	engine engine
}

// whereFilters caches compiled Where filters by whereKey, as Table caches
// its own, so a filter struct is reflected over once.
var whereFilters sync.Map

func (w whereFragment) appendSQL(b *statementBuilder) error {
	column := func(name string) (string, error) {
		for part := range strings.SplitSeq(name, ".") {
			if !identifier(part) {
				return "", fmt.Errorf("invalid column %q", name)
			}
		}
		return b.dialect.qualified(name), nil
	}
	tmp := statementBuilder{dialect: b.dialect, values: b.values}
	var count int
	if args, ok := w.filter.(Args); ok {
		var err error
		if count, err = appendArgsFilter(&tmp, args, "", column); err != nil {
			return err
		}
	} else {
		v, err := filterValue(w.filter)
		if err != nil {
			return err
		}
		if v.IsValid() {
			key := whereKey{v.Type(), b.dialect.engine}
			cached, ok := whereFilters.Load(key)
			if !ok {
				cached, _ = whereFilters.LoadOrStore(key, compileFilter(v.Type(), column))
			}
			p := cached.(filterPlan)
			if p.err != nil {
				return p.err
			}
			if count, err = p.append(&tmp, v, ""); err != nil {
				return err
			}
		}
	}
	if count == 0 {
		b.WriteString(b.dialect.trueSQL())
		return nil
	}
	b.WriteByte('(')
	b.WriteString(tmp.String())
	b.WriteByte(')')
	b.values = tmp.values
	return nil
}

func (d Dialect) trueSQL() string {
	if d.engine == postgres {
		return "TRUE"
	}
	return "1=1"
}

func (d Dialect) falseSQL() string {
	if d.engine == postgres {
		return "FALSE"
	}
	return "1=0"
}

// appendArgsFilter writes one equality condition per key in key order. A
// nil value or empty option matches NULL, a slice matches any of its
// elements, and an empty slice matches no row.
func appendArgsFilter(b *statementBuilder, args Args, prefix string, column func(string) (string, error)) (int, error) {
	for i, name := range slices.Sorted(maps.Keys(args)) {
		col, err := column(name)
		if err != nil {
			return 0, classify(ErrInvalid, err)
		}
		value := args[name]
		if _, ok := value.(Fragment); ok {
			return 0, classify(ErrInvalid, fmt.Errorf("filter value for %q is a SQL fragment", name))
		}
		if i == 0 {
			b.WriteString(prefix)
		} else {
			b.WriteString(" AND ")
		}
		if nullValue(value) {
			b.WriteString(col + " IS NULL")
			continue
		}
		list := expandValue(value)
		switch {
		case !list.IsValid():
			b.WriteString(col + " = ")
			b.bind(value)
		case list.Len() == 0:
			b.WriteString(b.dialect.falseSQL())
		default:
			b.WriteString(col + " IN (")
			for j := range list.Len() {
				if j != 0 {
					b.WriteString(", ")
				}
				b.bind(list.Index(j).Interface())
			}
			b.WriteByte(')')
		}
	}
	return len(args), nil
}

func nullValue(value any) bool {
	if option, ok := value.(interface{ IsNone() bool }); ok {
		return option.IsNone()
	}
	v := reflect.ValueOf(value)
	return !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil()
}

type zeroer interface{ IsZero() bool }

var zeroerType = reflect.TypeFor[zeroer]()

// isZero follows encoding/json's omitzero: an IsZero method wins over the
// zero value of the type.
func isZero(v reflect.Value) bool {
	if v.Kind() == reflect.Pointer && v.IsNil() {
		return true
	}
	if v.Type().Implements(zeroerType) {
		return v.Interface().(zeroer).IsZero()
	}
	return v.IsZero()
}

func filterValue(filter any) (reflect.Value, error) {
	v := reflect.ValueOf(filter)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.IsValid() && (v.Kind() != reflect.Struct || isScalar(v.Type())) {
		return reflect.Value{}, classify(ErrInvalid, fmt.Errorf("filter must be a struct, Args or nil, got %T", filter))
	}
	return v, nil
}

func optionElement(typ reflect.Type) (reflect.Type, bool) {
	if typ.PkgPath() != reflect.TypeFor[fp.Option[bool]]().PkgPath() || !strings.HasPrefix(typ.Name(), "Option[") {
		return typ, false
	}
	get, _ := typ.MethodByName("Get")
	return get.Type.Out(0), true
}

func compileFilter(typ reflect.Type, column func(string) (string, error)) filterPlan {
	var p filterPlan
	p.err = walkFields(typ, nil, func(f reflect.StructField, name string, tags []string, path []int) error {
		where := typ.Name() + "." + f.Name
		op, omitZero := "eq", false
		operators := tags[:0:0]
		for _, tag := range tags {
			if tag != "omitzero" {
				operators = append(operators, tag)
			} else if omitZero {
				return classify(ErrInvalid, fmt.Errorf("%s: duplicate omitzero", where))
			} else {
				omitZero = true
			}
		}
		switch len(operators) {
		case 0:
		case 1:
			op = operators[0]
		default:
			return classify(ErrInvalid, fmt.Errorf("%s: expected one filter operator", where))
		}
		col, err := column(name)
		if err != nil {
			return classify(ErrInvalid, fmt.Errorf("%s: %w", where, err))
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		element, isOption := optionElement(ft)
		switch op {
		case "eq", "ne", "lt", "lte", "gt", "gte":
			if !isScalar(ft) && !ft.Implements(valuerType) {
				return classify(ErrInvalid, fmt.Errorf("%s: %s requires a scalar", where, op))
			}
		case "in":
			if ft.Kind() != reflect.Slice || !columnType(ft.Elem()) {
				return classify(ErrInvalid, fmt.Errorf("%s: in requires a slice of scalars", where))
			}
		case "contains", "prefix", "suffix", "icontains", "iprefix", "isuffix":
			if element.Kind() != reflect.String {
				return classify(ErrInvalid, fmt.Errorf("%s: %s requires a string", where, op))
			}
		case "null":
			if !isOption || element != reflect.TypeFor[bool]() {
				return classify(ErrInvalid, fmt.Errorf("%s: null requires fp.Option[bool]", where))
			}
		default:
			return classify(ErrInvalid, fmt.Errorf("%s: unknown filter operator %q", where, op))
		}
		p.conditions = append(p.conditions, condition{path, col, op, isOption, omitZero})
		return nil
	})
	return p
}

func (t *Table[T]) column(name string) (string, error) {
	index, ok := t.byName[asciiLower(name)]
	if !ok {
		return "", fmt.Errorf("table %s has no column %q", t.name, name)
	}
	return t.columns[index].sql, nil
}

// filter appends the conditions of a filter struct, Args or nil.
func (t *Table[T]) filter(b *statementBuilder, filter any, prefix string) (int, error) {
	if args, ok := filter.(Args); ok {
		return appendArgsFilter(b, args, prefix, t.column)
	}
	v, err := filterValue(filter)
	if err != nil || !v.IsValid() {
		return 0, err
	}
	cached, ok := t.filters.Load(v.Type())
	if !ok {
		cached, _ = t.filters.LoadOrStore(v.Type(), compileFilter(v.Type(), t.column))
	}
	p := cached.(filterPlan)
	if p.err != nil {
		return 0, p.err
	}
	return p.append(b, v, prefix)
}

func (p filterPlan) append(b *statementBuilder, v reflect.Value, prefix string) (int, error) {
	count := 0
	for _, c := range p.conditions {
		value := v.FieldByIndex(c.path)
		if c.omitZero && isZero(value) {
			continue
		}
		for value.Kind() == reflect.Pointer && !value.IsNil() {
			value = value.Elem()
		}
		// Only a nil in list omits the condition. Byte comparisons bind scalars. An empty, non-nil in list
		// matches no row, as it does in Args, so it cannot widen a bulk write.
		if value.Kind() == reflect.Pointer || c.operator == "in" && value.Kind() == reflect.Slice && value.IsNil() {
			continue
		}
		if c.useOption && value.Interface().(interface{ IsNone() bool }).IsNone() {
			continue
		}
		if count == 0 {
			b.WriteString(prefix)
		} else {
			b.WriteString(" AND ")
		}
		if err := c.append(b, value); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

var comparison = map[string]string{"eq": " = ", "ne": " <> ", "lt": " < ", "lte": " <= ", "gt": " > ", "gte": " >= "}
var likeEscapes = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func (c condition) append(b *statementBuilder, value reflect.Value) error {
	if op, ok := comparison[c.operator]; ok {
		b.WriteString(c.column + op)
		b.bind(value.Interface())
		return nil
	}
	switch c.operator {
	case "in":
		if value.Len() == 0 {
			b.WriteString(b.dialect.falseSQL())
			return nil
		}
		b.WriteString(c.column + " IN (")
		for i := range value.Len() {
			if i != 0 {
				b.WriteString(", ")
			}
			b.bind(value.Index(i).Interface())
		}
		b.WriteByte(')')
	case "null":
		b.WriteString(c.column)
		if value.Interface().(fp.Option[bool]).MustGet() {
			b.WriteString(" IS NULL")
		} else {
			b.WriteString(" IS NOT NULL")
		}
	default:
		text := value.String()
		if c.useOption {
			v, err := value.Interface().(driver.Valuer).Value()
			if err != nil {
				return classify(ErrInvalid, err)
			}
			text = v.(string)
		}
		match, insensitive := strings.CutPrefix(c.operator, "i")
		text = likeEscapes.Replace(text)
		if match != "prefix" {
			text = "%" + text
		}
		if match != "suffix" {
			text += "%"
		}
		switch {
		case !insensitive:
			b.WriteString(c.column + " LIKE ")
			b.bind(text)
		case b.dialect.engine == postgres:
			b.WriteString(c.column + " ILIKE ")
			b.bind(text)
		default:
			b.WriteString("LOWER(" + c.column + ") LIKE LOWER(")
			b.bind(text)
			b.WriteByte(')')
		}
		b.WriteString(" ESCAPE '!'")
	}
	return nil
}

// Count returns the number of matching rows.
func (t *Table[T]) Count(ctx context.Context, filter any) (int64, error) {
	b := statementBuilder{dialect: t.db.dialect}
	b.WriteString("SELECT COUNT(*) FROM " + t.sqlName)
	if _, err := t.filter(&b, filter, " WHERE "); err != nil {
		return 0, wrap("count", t.name, err)
	}
	return readOne[int64](t.db, ctx, t.stmt("count", b.String()), b.values, false)
}

// Exists reports whether any row matches.
func (t *Table[T]) Exists(ctx context.Context, filter any) (bool, error) {
	b := statementBuilder{dialect: t.db.dialect}
	b.WriteString("SELECT EXISTS (SELECT 1 FROM " + t.sqlName)
	if _, err := t.filter(&b, filter, " WHERE "); err != nil {
		return false, wrap("exists", t.name, err)
	}
	b.WriteByte(')')
	return readOne[bool](t.db, ctx, t.stmt("exists", b.String()), b.values, false)
}

// UpdateWhere sets columns on matching rows and returns the affected row
// count. It sets updated columns to the current time and increments the
// version itself; naming a key, auto, created, updated or version column in
// set fails with ErrInvalid. MySQL counts only changed rows unless the DSN
// sets clientFoundRows. A filter with no active condition fails with
// ErrEmptyFilter.
func (t *Table[T]) UpdateWhere(ctx context.Context, filter any, set Args) (int64, error) {
	const op = "update_where"
	b := statementBuilder{dialect: t.db.dialect}
	b.WriteString("UPDATE " + t.sqlName + " SET ")
	sets := make(map[int]any, len(set))
	for name, value := range set {
		i, ok := t.byName[asciiLower(name)]
		// Managed columns, updated included, are written by cask.
		if !ok || t.columns[i].flags != 0 {
			return 0, wrap(op, t.name, classify(ErrInvalid, fmt.Errorf("cannot set column %q", name)))
		}
		if _, exists := sets[i]; exists {
			return 0, wrap(op, t.name, classify(ErrInvalid, fmt.Errorf("repeated column %q", name)))
		}
		sets[i] = value
	}
	keys := make([]int, 0, len(sets))
	for i := range sets {
		keys = append(keys, i)
	}
	slices.Sort(keys)
	n := 0
	write := func(col string, value any) {
		if n != 0 {
			b.WriteString(", ")
		}
		n++
		b.WriteString(col + " = ")
		b.bind(value)
	}
	for _, i := range keys {
		write(t.columns[i].sql, sets[i])
	}
	if len(t.updated) != 0 {
		now := t.db.timestamp()
		for _, i := range t.updated {
			write(t.columns[i].sql, now)
		}
	}
	if t.version >= 0 {
		if n != 0 {
			b.WriteString(", ")
		}
		n++
		col := t.columns[t.version].sql
		b.WriteString(col + " = " + col + " + 1")
	}
	count, err := t.filter(&b, filter, " WHERE ")
	switch {
	case err != nil:
		return 0, wrap(op, t.name, err)
	case count == 0:
		return 0, wrap(op, t.name, ErrEmptyFilter)
	case n == 0:
		return 0, wrap(op, t.name, classify(ErrInvalid, errors.New("no columns to update")))
	}
	return t.changeWhere(ctx, op, &b)
}

// DeleteWhere removes matching rows and returns how many were removed.
// A filter with no active condition fails with ErrEmptyFilter.
func (t *Table[T]) DeleteWhere(ctx context.Context, filter any) (int64, error) {
	const op = "delete_where"
	b := statementBuilder{dialect: t.db.dialect}
	b.WriteString("DELETE FROM " + t.sqlName)
	count, err := t.filter(&b, filter, " WHERE ")
	if err != nil {
		return 0, wrap(op, t.name, err)
	}
	if count == 0 {
		return 0, wrap(op, t.name, ErrEmptyFilter)
	}
	return t.changeWhere(ctx, op, &b)
}

func (t *Table[T]) changeWhere(ctx context.Context, op string, b *statementBuilder) (int64, error) {
	result, err := t.db.exec(ctx, t.stmt(op, b.String()), b.values)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return n, wrap(op, t.name, err)
}
