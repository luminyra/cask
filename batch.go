package cask

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

// UpsertOption adjusts Upsert and UpsertAll.
type UpsertOption interface{ upsertOption() }

type conflictOption []string

func (conflictOption) upsertOption() {}

type setOption []string

func (setOption) upsertOption() {}

type nothingOption struct{}

func (nothingOption) upsertOption() {}

// OnConflict names the unique columns of the conflict. The default is the
// primary key. MySQL ignores it for detection and uses any unique key.
func OnConflict(columns ...string) UpsertOption { return conflictOption(slices.Clone(columns)) }

// Set limits the columns updated on a conflict. The default is every writable column.
func Set(columns ...string) UpsertOption { return setOption(slices.Clone(columns)) }

// DoNothing keeps the existing row on a conflict.
func DoNothing() UpsertOption { return nothingOption{} }

type upsertPlan struct {
	keys    []int
	sets    []int
	nothing bool
}

func (t *Table[T]) columnIndexes(names []string) ([]int, error) {
	var indexes []int
	for _, name := range names {
		n, ok := t.byName[asciiLower(name)]
		if !ok || slices.Contains(indexes, n) {
			return nil, classify(ErrInvalid, fmt.Errorf("unknown or repeated column %q", name))
		}
		indexes = append(indexes, n)
	}
	return indexes, nil
}

func (t *Table[T]) compileUpsert(opts []UpsertOption) (upsertPlan, error) {
	p := upsertPlan{keys: t.pk}
	writable := t.writable
	explicitSet := false
	for _, opt := range opts {
		switch v := opt.(type) {
		case conflictOption:
			keys, err := t.columnIndexes(v)
			if err != nil || len(keys) == 0 {
				return p, classify(ErrInvalid, errors.New("OnConflict requires unique column names"))
			}
			p.keys = keys
		case setOption:
			explicitSet = true
			var err error
			writable, err = t.columnIndexes(v)
			if err != nil {
				return p, err
			}
		case nothingOption:
			p.nothing = true
		default:
			return p, classify(ErrInvalid, errors.New("invalid upsert option"))
		}
	}
	if p.nothing {
		if explicitSet {
			return p, classify(ErrInvalid, errors.New("DoNothing cannot be combined with Set"))
		}
		return p, nil
	}
	for _, i := range writable {
		if t.columns[i].flags == versionFlag || t.columns[i].flags == updatedFlag {
			continue
		}
		if t.columns[i].flags != 0 || slices.Contains(p.keys, i) {
			if explicitSet {
				return p, classify(ErrInvalid, fmt.Errorf("cannot update conflict or managed column %q", t.columns[i].name))
			}
			continue
		}
		p.sets = append(p.sets, i)
	}
	p.sets = append(p.sets, t.updated...)
	if t.version >= 0 {
		p.sets = append(p.sets, t.version)
	}
	p.nothing = len(p.sets) == 0
	return p, nil
}

func (t *Table[T]) insertValues(rows int) string {
	if len(t.insert) == 0 {
		if t.db.dialect.engine == mysql {
			return "INSERT INTO " + t.sqlName + " () VALUES ()"
		}
		return "INSERT INTO " + t.sqlName + " DEFAULT VALUES"
	}
	var sql strings.Builder
	sql.WriteString("INSERT INTO ")
	sql.WriteString(t.sqlName)
	sql.WriteString(" (")
	sql.WriteString(t.columnSQL(t.insert))
	sql.WriteString(") VALUES ")
	n := 0
	for row := range rows {
		if row != 0 {
			sql.WriteString(", ")
		}
		sql.WriteByte('(')
		for i := range t.insert {
			if i != 0 {
				sql.WriteString(", ")
			}
			n++
			sql.WriteString(t.db.dialect.placeholder(n))
		}
		sql.WriteByte(')')
	}
	return sql.String()
}

func (t *Table[T]) upsertSQL(rows int, p upsertPlan, returned []int) string {
	query := t.insertValues(rows)
	d := t.db.dialect.engine
	prefix, excluded := " ON CONFLICT ("+t.columnSQL(p.keys)+") DO UPDATE SET ", "EXCLUDED."
	if d == sqlite {
		excluded = "excluded."
	}
	if d == mysql {
		prefix, excluded = " AS new ON DUPLICATE KEY UPDATE ", "new."
	}
	if p.nothing {
		if d == mysql {
			pk := t.columns[t.pk[0]].sql
			return query + " ON DUPLICATE KEY UPDATE " + pk + " = " + pk
		}
		return query + " ON CONFLICT (" + t.columnSQL(p.keys) + ") DO NOTHING" + t.returning(returned)
	}
	terms := make([]string, 0, len(p.sets))
	for _, idx := range p.sets {
		col := t.columns[idx].sql
		right := excluded + col
		if idx == t.version {
			right = t.sqlName + "." + col + " + 1"
		}
		terms = append(terms, col+" = "+right)
	}
	return query + prefix + strings.Join(terms, ", ") + t.returning(returned)
}

// Upsert inserts row or updates it on a conflict. It fills auto, created
// and version fields from the stored row.
func (t *Table[T]) Upsert(ctx context.Context, row *T, opts ...UpsertOption) error {
	const op = "upsert"
	p, err := t.compileUpsert(opts)
	if err != nil {
		return wrap(op, t.name, err)
	}
	if row == nil {
		return wrap(op, t.name, classify(ErrInvalid, errors.New("nil row")))
	}
	if len(t.insert) == 0 && t.db.dialect.engine == sqlite && slices.Equal(p.keys, t.pk) {
		// SQLite does not accept an UPSERT clause with DEFAULT VALUES.
		// A database-generated primary key has no supplied key to match.
		return t.Insert(ctx, row)
	}
	if len(t.insert) == 0 && t.db.dialect.engine == sqlite {
		return wrap(op, t.name, classify(ErrInvalid, errors.New("SQLite UPSERT requires supplied columns")))
	}
	copy := *row
	value := reflect.ValueOf(&copy).Elem()
	if err := t.initRow(op, value, reflect.ValueOf(t.db.timestamp())); err != nil {
		return err
	}
	returned := t.upsertReadFields(p)
	stmt := t.stmt(op, t.upsertSQL(1, p, returned))
	args := t.values(nil, value, t.insert)
	switch d := t.db.dialect.engine; {
	case d == mysql:
		err = t.db.Tx(ctx, func(ctx context.Context) error {
			result, err := t.db.exec(ctx, stmt, args)
			if err != nil {
				return err
			}
			for _, i := range p.keys {
				if t.integerAutoKey(i) {
					if err := setInsertID(result, t.field(value, i)); err != nil {
						return wrap(op, t.name, err)
					}
				}
			}
			return t.loadFields(ctx, op, value, p.keys, returned)
		})
	case p.nothing && len(returned) != 0:
		err = t.db.Tx(ctx, func(ctx context.Context) error {
			err := t.scanOneFields(ctx, stmt, args, value, returned, true)
			if errors.Is(err, ErrNotFound) {
				return t.loadFields(ctx, op, value, p.keys, returned)
			}
			return err
		})
	case len(returned) != 0:
		err = t.scanOneFields(ctx, stmt, args, value, returned, true)
	default:
		_, err = t.db.exec(ctx, stmt, args)
	}
	if err == nil {
		*row = copy
	}
	return err
}

func (t *Table[T]) upsertReadFields(p upsertPlan) []int {
	if p.nothing && len(t.updated) != 0 {
		return append(slices.Clone(t.returnUpsert), t.updated...)
	}
	return t.returnUpsert
}

// InsertAll writes rows in batches within one transaction. Auto fields are
// filled only when the application supplies the primary key.
func (t *Table[T]) InsertAll(ctx context.Context, rows []T) error {
	return t.writeAll(ctx, "insert_all", rows, nil)
}

// UpsertAll upserts many rows in batches within one transaction. It fills
// auto, created and version fields from the stored rows, by RETURNING where
// the database and table allow it and otherwise by reading the rows back by
// conflict key. A row keeps the values of a new row when its conflict key
// includes a generated column, or, on MySQL, when no stored row has its
// conflict key because another unique key matched.
func (t *Table[T]) UpsertAll(ctx context.Context, rows []T, opts ...UpsertOption) error {
	if len(rows) == 0 {
		return nil
	}
	p, err := t.compileUpsert(opts)
	if err != nil {
		return wrap("upsert", t.name, err)
	}
	if len(t.insert) == 0 && t.db.dialect.engine == sqlite {
		if !slices.Equal(p.keys, t.pk) {
			return wrap("upsert", t.name, classify(ErrInvalid, errors.New("SQLite UPSERT requires supplied columns")))
		}
		return t.writeAll(ctx, "upsert", rows, nil)
	}
	return t.writeAll(ctx, "upsert", rows, &p)
}

func (t *Table[T]) writeAll(ctx context.Context, op string, rows []T, upsert *upsertPlan) error {
	if len(rows) == 0 {
		return nil
	}
	size := 1
	if len(t.insert) != 0 {
		size = min(1000, t.db.dialect.parameterLimit()/len(t.insert))
		if size == 0 {
			return wrap(op, t.name, classify(ErrInvalid, errors.New("row exceeds the dialect parameter limit")))
		}
	}
	work := make([]T, len(rows))
	now := reflect.ValueOf(t.db.timestamp())
	err := t.db.Tx(ctx, func(ctx context.Context) error {
		copy(work, rows)
		for i := range work {
			if err := t.initRow(op, reflect.ValueOf(&work[i]).Elem(), now); err != nil {
				return err
			}
		}
		for batch := range slices.Chunk(work, size) {
			if err := t.writeBatch(ctx, op, batch, upsert); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		copy(rows, work)
	}
	return err
}

func (t *Table[T]) batchColumns(p *upsertPlan) (key, returned []int) {
	if t.db.dialect.engine == mysql {
		return nil, nil
	}
	for _, i := range t.pk {
		if t.columns[i].flags&autoFlag != 0 {
			return nil, nil
		}
	}
	key, returned = t.pk, t.auto
	if p != nil {
		key, returned = p.keys, t.upsertReadFields(*p)
		// A generated conflict key is not known for all input rows.
		for _, i := range key {
			if t.columns[i].flags&(autoFlag|readonlyFlag) != 0 {
				return nil, nil
			}
		}
	}
	if len(returned) == 0 {
		return nil, nil
	}
	return key, returned
}

func (t *Table[T]) writeBatch(ctx context.Context, op string, batch []T, upsert *upsertPlan) error {
	key, output := t.batchColumns(upsert)
	returned := slices.Clone(key)
	for _, n := range output {
		if !slices.Contains(returned, n) {
			returned = append(returned, n)
		}
	}
	query := t.insertValues(len(batch)) + t.returning(returned)
	if upsert != nil {
		query = t.upsertSQL(len(batch), *upsert, returned)
	}
	args := make([]any, 0, len(t.insert)*len(batch))
	for i := range batch {
		args = t.values(args, reflect.ValueOf(&batch[i]).Elem(), t.insert)
	}
	stmt := t.stmt(op, query)
	stmt.Rows = len(batch)
	if len(returned) == 0 {
		if _, err := t.db.exec(ctx, stmt, args); err != nil {
			return err
		}
		if upsert != nil {
			return t.reloadBatch(ctx, op, batch, *upsert)
		}
		return nil
	}
	return t.readBatch(ctx, stmt, args, batch, key, returned, output, upsert)
}

// reloadBatch reads the fields an upsert statement could not return, such as
// auto, created and version, back by conflict key in the same transaction,
// so a row that updated a stored one gets the stored values rather than
// those of a new row. It does nothing when a conflict column is generated,
// and leaves a row alone when no stored row has its key, as when MySQL
// matched another unique key.
func (t *Table[T]) reloadBatch(ctx context.Context, op string, batch []T, p upsertPlan) error {
	output := t.upsertReadFields(p)
	if len(output) == 0 {
		return nil
	}
	for _, i := range p.keys {
		if t.columns[i].flags&(autoFlag|readonlyFlag) != 0 {
			return nil
		}
	}
	d := t.db.dialect
	targets := make(map[string][]int, len(batch))
	var list strings.Builder
	args := make([]any, 0, len(p.keys)*len(batch))
	for i := range batch {
		row := reflect.ValueOf(&batch[i]).Elem()
		key, err := t.batchKey(row, p.keys)
		if err != nil {
			return wrap(op, t.name, classify(ErrInvalid, err))
		}
		if _, seen := targets[key]; !seen {
			if len(args) != 0 {
				list.WriteString(", ")
			}
			if len(p.keys) > 1 {
				list.WriteByte('(')
			}
			for j := range p.keys {
				if j != 0 {
					list.WriteString(", ")
				}
				list.WriteString(d.placeholder(len(args) + j + 1))
			}
			if len(p.keys) > 1 {
				list.WriteByte(')')
			}
			args = t.values(args, row, p.keys)
		}
		targets[key] = append(targets[key], i)
	}
	match := t.columnSQL(p.keys) + " IN ("
	if len(p.keys) > 1 {
		// Row values: SQLite takes a list of them only from VALUES.
		match = "(" + t.columnSQL(p.keys) + ") IN ("
		if d.engine == sqlite {
			match += "VALUES "
		}
	}
	returned := slices.Clone(p.keys)
	for _, n := range output {
		if !slices.Contains(returned, n) {
			returned = append(returned, n)
		}
	}
	query := "SELECT " + t.columnSQL(returned) + " FROM " + t.sqlName + " WHERE " + match + list.String() + ")"
	err := t.db.query(ctx, t.stmt(op, query), args, true, func(rows *sql.Rows) error {
		var temp T
		v := reflect.ValueOf(&temp).Elem()
		for rows.Next() {
			if err := t.scanFields(rows, v, returned); err != nil {
				return err
			}
			key, err := t.batchKey(v, p.keys)
			if err != nil {
				return err
			}
			for _, i := range targets[key] {
				row := reflect.ValueOf(&batch[i]).Elem()
				for _, field := range output {
					t.field(row, field).Set(t.field(v, field))
				}
			}
			delete(targets, key)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	// A stored key the database spells otherwise, padded or in another
	// case, did not match; read those rows by key one by one. A row with no
	// stored match keeps its values.
	for _, rows := range targets {
		for _, i := range rows {
			err := t.loadFields(ctx, op, reflect.ValueOf(&batch[i]).Elem(), p.keys, output)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

func (t *Table[T]) batchKey(row reflect.Value, key []int) (string, error) {
	values := t.values(nil, row, key)
	for i, value := range values {
		// Databases return stored times in their own zone and precision.
		if at, ok := value.(time.Time); ok {
			values[i] = at.UTC().Truncate(time.Microsecond)
			continue
		}
		values[i] = sortKey(value)
	}
	bytes, err := json.Marshal(values)
	return string(bytes), err
}

func (t *Table[T]) readBatch(ctx context.Context, stmt Statement, args []any, batch []T, key, returned, output []int, p *upsertPlan) error {
	pending := make(map[string]int, len(batch))
	for i := range batch {
		value, err := t.batchKey(reflect.ValueOf(&batch[i]).Elem(), key)
		if err != nil {
			return wrap(stmt.Op, t.name, classify(ErrInvalid, err))
		}
		// INSERT lets the database report duplicate primary keys so the
		// caller gets the same conflict and driver cause as a single write.
		if _, exists := pending[value]; exists && p != nil {
			return wrap(stmt.Op, t.name, classify(ErrInvalid, errors.New("duplicate batch key")))
		}
		pending[value] = i
	}
	// A database may return a key other than the one written: CHAR pads it,
	// and a case-insensitive collation keeps the stored spelling on
	// conflict. Such rows are read back one by one by key, which the
	// database compares under its own rules.
	unmatched := 0
	err := t.db.query(ctx, stmt, args, true, func(rows *sql.Rows) error {
		var temp T
		v := reflect.ValueOf(&temp).Elem()
		for rows.Next() {
			if err := t.scanFields(rows, v, returned); err != nil {
				return err
			}
			value, err := t.batchKey(v, key)
			if err != nil {
				return err
			}
			i, ok := pending[value]
			if !ok {
				unmatched++
				continue
			}
			row := reflect.ValueOf(&batch[i]).Elem()
			for _, field := range output {
				t.field(row, field).Set(t.field(v, field))
			}
			delete(pending, value)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	if unmatched == 0 && (p == nil || !p.nothing) {
		return wrap(stmt.Op, t.name, classify(ErrInvalid, errors.New("missing returned batch rows")))
	}
	for _, i := range pending {
		if err := t.loadFields(ctx, stmt.Op, reflect.ValueOf(&batch[i]).Elem(), key, output); err != nil {
			return err
		}
	}
	return nil
}
