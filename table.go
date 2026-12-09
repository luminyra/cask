package cask

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

type columnFlag uint8

const (
	pkFlag columnFlag = 1 << iota
	autoFlag
	createdFlag
	updatedFlag
	versionFlag
	readonlyFlag
)

type column struct {
	name, sql string
	path      []int
	typ       reflect.Type
	flags     columnFlag
}

type tableKey struct {
	typ  reflect.Type
	name string
}

// Table maps rows of T to one database table. It is safe for concurrent use.
type Table[T any] struct {
	db                 *DB
	name, sqlName      string
	columns            []column
	byName             map[string]int
	pk, auto           []int
	insert, writable   []int
	returnUpsert       []int
	times, updated     []int
	version            int
	insertSQL, getSQL  string
	deleteSQL, baseSQL string
	updateSQL          string
	filters            sync.Map
}

// Table returns the table called name, holding rows of T. It panics if T
// is not a valid table row type. Call it during application assembly.
func (db *DB) Table[T any](name string) *Table[T] {
	typ := reflect.TypeFor[T]()
	key := tableKey{typ, name}
	if existing, ok := db.tables.Load(key); ok {
		return existing.(*Table[T])
	}
	t := &Table[T]{db: db, name: name, byName: make(map[string]int), version: -1}
	if err := t.compile(typ); err != nil {
		panic(fmt.Sprintf("cask: table %s: %v", name, err))
	}
	actual, _ := db.tables.LoadOrStore(key, t)
	return actual.(*Table[T])
}

// Name returns the table name.
func (t *Table[T]) Name() string { return t.name }

func (t *Table[T]) compile(typ reflect.Type) error {
	if typ.Kind() != reflect.Struct || isScalar(typ) {
		return fmt.Errorf("%s is not a row struct", typ)
	}
	if t.name == "" || strings.ContainsAny(t.name, "'\"`\x00") {
		return fmt.Errorf("invalid table name %q", t.name)
	}
	for part := range strings.SplitSeq(t.name, ".") {
		if part == "" {
			return fmt.Errorf("invalid table name %q", t.name)
		}
	}
	t.sqlName = t.db.dialect.qualified(t.name)
	err := walkFields(typ, nil, func(f reflect.StructField, name string, tags []string, path []int) error {
		if rowStruct(f.Type) || !columnType(f.Type) {
			return fmt.Errorf("%s has unsupported table field type %s", f.Name, f.Type)
		}
		if strings.ContainsRune(name, '\x00') {
			return fmt.Errorf("%s has invalid column name %q", f.Name, name)
		}
		if _, exists := t.byName[asciiLower(name)]; exists {
			return fmt.Errorf("duplicate column %q", name)
		}
		flags, err := tableFlags(tags)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		i := len(t.columns)
		if flags == versionFlag && (!integer(f.Type) || t.version >= 0) {
			return fmt.Errorf("%s: expected a single integer version field", f.Name)
		}
		if flags&(createdFlag|updatedFlag) != 0 && f.Type != reflect.TypeFor[time.Time]() {
			return fmt.Errorf("%s: timestamp field must be time.Time", f.Name)
		}
		if flags&(createdFlag|updatedFlag) != 0 {
			t.times = append(t.times, i)
		}
		switch flags {
		case updatedFlag:
			t.updated = append(t.updated, i)
		case versionFlag:
			t.version = i
		}
		t.byName[asciiLower(name)] = i
		t.columns = append(t.columns, column{name, t.db.dialect.quote(name), path, f.Type, flags})
		if flags&pkFlag != 0 {
			t.pk = append(t.pk, i)
		}
		if flags&autoFlag != 0 {
			t.auto = append(t.auto, i)
		}
		if flags&(autoFlag|readonlyFlag) == 0 {
			t.insert = append(t.insert, i)
		}
		if flags == 0 {
			t.writable = append(t.writable, i)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(t.pk) == 0 {
		return errors.New("missing primary key")
	}

	t.returnUpsert = append(t.returnUpsert, t.auto...)
	all := make([]int, len(t.columns))
	for i, col := range t.columns {
		all[i] = i
		if col.flags == createdFlag {
			t.returnUpsert = append(t.returnUpsert, i)
		}
	}
	if t.version >= 0 {
		t.returnUpsert = append(t.returnUpsert, t.version)
	}
	t.baseSQL = "SELECT " + t.columnSQL(all) + " FROM " + t.sqlName
	t.getSQL = t.baseSQL + " WHERE " + t.keySQL(t.pk, 0)
	t.deleteSQL = "DELETE FROM " + t.sqlName + " WHERE " + t.keySQL(t.pk, 0)
	t.insertSQL = t.insertValues(1) + t.returning(t.auto)
	if len(t.writable) != 0 || len(t.updated) != 0 || t.version >= 0 {
		t.updateSQL = t.makeUpdate(t.writable)
	}
	return nil
}

func columnType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		if isScalar(t) || t.Implements(valuerType) {
			return true
		}
		t = t.Elem()
	}
	return isScalar(t) || t.Implements(valuerType)
}

func integer(t reflect.Type) bool {
	return t.Kind() >= reflect.Int && t.Kind() <= reflect.Uint64
}

func tableFlags(tags []string) (columnFlag, error) {
	values := map[string]columnFlag{"pk": pkFlag, "auto": autoFlag, "created": createdFlag,
		"updated": updatedFlag, "version": versionFlag, "readonly": readonlyFlag}
	var flags columnFlag
	for _, tag := range tags {
		flag := values[tag]
		if flag == 0 || flags&flag != 0 {
			return 0, fmt.Errorf("unknown or duplicate tag option %q", tag)
		}
		flags |= flag
	}
	if flags != 0 && flags != pkFlag|autoFlag && flags&(flags-1) != 0 {
		return 0, fmt.Errorf("conflicting tag options %s", strings.Join(tags, ", "))
	}
	return flags, nil
}

func (t *Table[T]) columnSQL(index []int) string {
	columns := make([]string, len(index))
	for i, n := range index {
		columns[i] = t.columns[n].sql
	}
	return strings.Join(columns, ", ")
}

func (t *Table[T]) keySQL(fields []int, offset int) string {
	terms := make([]string, len(fields))
	for i, idx := range fields {
		terms[i] = t.columns[idx].sql + " = " + t.db.dialect.placeholder(offset+i+1)
	}
	return strings.Join(terms, " AND ")
}

func (t *Table[T]) returning(fields []int) string {
	if len(fields) == 0 || t.db.dialect.engine == mysql {
		return ""
	}
	return " RETURNING " + t.columnSQL(fields)
}

func (t *Table[T]) stmt(op, sql string) Statement {
	return Statement{Op: op, Table: t.name, SQL: sql}
}

func (t *Table[T]) field(row reflect.Value, column int) reflect.Value {
	return row.FieldByIndex(t.columns[column].path)
}

func (t *Table[T]) values(dst []any, row reflect.Value, columns []int) []any {
	for _, column := range columns {
		dst = append(dst, t.field(row, column).Interface())
	}
	return dst
}

func (t *Table[T]) scanFields(rows *sql.Rows, row reflect.Value, fields []int) error {
	// SELECT 1 is used to confirm that a row exists when there is nothing to fill.
	if len(fields) == 0 {
		return rows.Scan(discardColumn{})
	}
	dst := make([]any, len(fields))
	for i, field := range fields {
		dst[i] = t.field(row, field).Addr().Interface()
	}
	return rows.Scan(dst...)
}

func (t *Table[T]) scanOneFields(ctx context.Context, stmt Statement, args []any, row reflect.Value, fields []int, write bool) error {
	return t.db.query(ctx, stmt, args, write, func(rows *sql.Rows) error {
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return ErrNotFound
		}
		if err := t.scanFields(rows, row, fields); err != nil {
			return err
		}
		if rows.Next() {
			return ErrTooManyRows
		}
		return rows.Err()
	})
}

func (t *Table[T]) loadFields(ctx context.Context, op string, row reflect.Value, find, returned []int) error {
	selection := t.columnSQL(returned)
	if len(returned) == 0 {
		selection = "1"
	}
	sql := "SELECT " + selection + " FROM " + t.sqlName + " WHERE " + t.keySQL(find, 0)
	return t.scanOneFields(ctx, t.stmt(op, sql), t.values(nil, row, find), row, returned, false)
}

func (t *Table[T]) validKey(op string, key []any) error {
	if len(key) != len(t.pk) {
		return wrap(op, t.name, classify(ErrInvalid, fmt.Errorf("expected %d key values, got %d", len(t.pk), len(key))))
	}
	return nil
}

// initRow checks the key and sets managed fields. now holds a time.Time so
// that batch writes box the shared timestamp once.
func (t *Table[T]) initRow(op string, row, now reflect.Value) error {
	for _, idx := range t.pk {
		if t.columns[idx].flags&autoFlag == 0 && t.field(row, idx).IsZero() {
			return wrap(op, t.name, classify(ErrInvalid, fmt.Errorf("primary key %q is zero", t.columns[idx].name)))
		}
	}
	for _, idx := range t.times {
		t.field(row, idx).Set(now)
	}
	if t.version >= 0 {
		field := t.field(row, t.version)
		if field.Kind() <= reflect.Int64 {
			field.SetInt(1)
		} else {
			field.SetUint(1)
		}
	}
	return nil
}

func (db *DB) timestamp() time.Time { return db.now().UTC().Truncate(time.Microsecond) }

// Insert writes row and fills its auto, created, updated and version fields.
func (t *Table[T]) Insert(ctx context.Context, row *T) error {
	const op = "insert"
	if row == nil {
		return wrap(op, t.name, classify(ErrInvalid, errors.New("nil row")))
	}
	copy := *row
	v := reflect.ValueOf(&copy).Elem()
	if err := t.initRow(op, v, reflect.ValueOf(t.db.timestamp())); err != nil {
		return err
	}
	stmt := t.stmt(op, t.insertSQL)
	args := t.values(nil, v, t.insert)
	var err error
	switch {
	case len(t.auto) == 0:
		_, err = t.db.exec(ctx, stmt, args)
	case t.db.dialect.engine != mysql:
		err = t.scanOneFields(ctx, stmt, args, v, t.auto, true)
	case len(t.auto) == 1 && t.integerAutoKey(t.auto[0]):
		var result sql.Result
		result, err = t.db.exec(ctx, stmt, args)
		if err == nil {
			err = setInsertID(result, t.field(v, t.auto[0]))
			err = wrap(op, t.name, err)
		}
	default:
		err = t.db.Tx(ctx, func(ctx context.Context) error {
			result, err := t.db.exec(ctx, stmt, args)
			if err != nil {
				return err
			}
			for _, pk := range t.pk {
				if t.integerAutoKey(pk) {
					if err := setInsertID(result, t.field(v, pk)); err != nil {
						return wrap(op, t.name, err)
					}
				} else if t.columns[pk].flags&autoFlag != 0 {
					return wrap(op, t.name, classify(ErrInvalid, errors.New("cannot read an unknown generated MySQL key")))
				}
			}
			return t.loadFields(ctx, op, v, t.pk, t.auto)
		})
	}
	if err == nil {
		*row = copy
	}
	return err
}

func (t *Table[T]) integerAutoKey(i int) bool {
	col := t.columns[i]
	return col.flags == pkFlag|autoFlag && integer(col.typ)
}

func setInsertID(result sql.Result, value reflect.Value) error {
	id, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if value.Kind() <= reflect.Int64 && !value.OverflowInt(id) {
		value.SetInt(id)
	} else if value.Kind() >= reflect.Uint && id >= 0 && !value.OverflowUint(uint64(id)) {
		value.SetUint(uint64(id))
	} else {
		return classify(ErrInvalid, fmt.Errorf("insert ID %d overflows %s", id, value.Type()))
	}
	return nil
}

// Get returns the row with the given primary key, in primary-key field order.
func (t *Table[T]) Get(ctx context.Context, key ...any) (T, error) {
	if err := t.validKey("get", key); err != nil {
		var zero T
		return zero, err
	}
	return readOne[T](t.db, ctx, t.stmt("get", t.getSQL), key, false)
}

// Delete removes the row with the given primary key, in primary-key field order.
func (t *Table[T]) Delete(ctx context.Context, key ...any) error {
	if err := t.validKey("delete", key); err != nil {
		return err
	}
	result, err := t.db.exec(ctx, t.stmt("delete", t.deleteSQL), key)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return wrap("delete", t.name, err)
	} else if n == 0 {
		return wrap("delete", t.name, ErrNotFound)
	}
	return nil
}

func (t *Table[T]) selected(row reflect.Value, fields []any) ([]int, error) {
	columns := make([]int, 0, len(fields))
	for _, ptr := range fields {
		found := -1
		for _, col := range t.writable {
			if ptr == t.field(row, col).Addr().Interface() {
				found = col
				break
			}
		}
		if found < 0 {
			return nil, classify(ErrInvalid, errors.New("update field must point to a writable row field"))
		}
		if slices.Contains(columns, found) {
			return nil, classify(ErrInvalid, errors.New("duplicate update field"))
		}
		columns = append(columns, found)
	}
	return columns, nil
}

func (t *Table[T]) makeUpdate(cols []int) string {
	var sets []string
	for i, col := range cols {
		sets = append(sets, t.columns[col].sql+" = "+t.db.dialect.placeholder(i+1))
	}
	n := len(cols)
	for _, idx := range t.updated {
		n++
		sets = append(sets, t.columns[idx].sql+" = "+t.db.dialect.placeholder(n))
	}
	where := t.keySQL(t.pk, n)
	if t.version >= 0 {
		col := t.columns[t.version].sql
		sets = append(sets, col+" = "+col+" + 1")
		where += " AND " + col + " = " + t.db.dialect.placeholder(n+len(t.pk)+1)
	}
	return "UPDATE " + t.sqlName + " SET " + strings.Join(sets, ", ") + " WHERE " + where + t.returning(t.auto)
}

// Update writes the given fields of row, or every writable field when none
// is given. Fields are pointers into row, such as &row.Name.
func (t *Table[T]) Update(ctx context.Context, row *T, fields ...any) error {
	const op = "update"
	if row == nil {
		return wrap(op, t.name, classify(ErrInvalid, errors.New("nil row")))
	}
	v := reflect.ValueOf(row).Elem()
	cols, query := t.writable, t.updateSQL
	if len(fields) != 0 {
		var err error
		cols, err = t.selected(v, fields)
		if err != nil {
			return wrap(op, t.name, err)
		}
		query = t.makeUpdate(cols)
	}
	if query == "" {
		return wrap(op, t.name, classify(ErrInvalid, errors.New("table has no fields to update")))
	}
	copy := *row
	next := reflect.ValueOf(&copy).Elem()
	args := t.values(nil, v, cols)
	if len(t.updated) != 0 {
		now := t.db.timestamp()
		value := reflect.ValueOf(now)
		for _, idx := range t.updated {
			args = append(args, now)
			t.field(next, idx).Set(value)
		}
	}
	args = t.values(args, v, t.pk)
	if t.version >= 0 {
		args = t.values(args, v, []int{t.version})
		if err := increment(t.field(next, t.version)); err != nil {
			return wrap(op, t.name, err)
		}
	}
	stmt := t.stmt(op, query)
	var err error
	if len(t.auto) != 0 && t.db.dialect.engine != mysql {
		err = t.scanOneFields(ctx, stmt, args, next, t.auto, true)
	} else {
		var result sql.Result
		result, err = t.db.exec(ctx, stmt, args)
		if err == nil {
			n, affectedErr := result.RowsAffected()
			if affectedErr != nil {
				return wrap(op, t.name, affectedErr)
			}
			if n == 0 {
				err = wrap(op, t.name, ErrNotFound)
			}
		}
	}
	// No matched row means a stale version or a missing row. MySQL also
	// reports no affected row when the values did not change.
	if errors.Is(err, ErrNotFound) && (t.version >= 0 || t.db.dialect.engine == mysql) {
		if readErr := t.loadFields(ctx, op, v, t.pk, nil); readErr != nil {
			return readErr
		}
		if t.version >= 0 {
			return wrap(op, t.name, ErrStale)
		}
		err = nil
	}
	if err == nil {
		*row = copy
	}
	return err
}

func increment(value reflect.Value) error {
	if value.Kind() <= reflect.Int64 {
		n := value.Int()
		if n+1 > n && !value.OverflowInt(n+1) {
			value.SetInt(n + 1)
			return nil
		}
	} else {
		n := value.Uint()
		if n+1 > n && !value.OverflowUint(n+1) {
			value.SetUint(n + 1)
			return nil
		}
	}
	return classify(ErrInvalid, errors.New("version overflows row field"))
}
