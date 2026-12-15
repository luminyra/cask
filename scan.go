package cask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/memo"
)

var (
	scannerType = reflect.TypeFor[sql.Scanner]()
	valuerType  = reflect.TypeFor[driver.Valuer]()
)

func isScalar(t reflect.Type) bool {
	if t.Implements(scannerType) || reflect.PointerTo(t).Implements(scannerType) ||
		t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[uuid.UUID]() {
		return true
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Slice:
		return t.Elem().Kind() == reflect.Uint8
	}
	return false
}

func rowStruct(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		if isScalar(t) {
			return false
		}
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && !isScalar(t) && !t.Implements(valuerType)
}

type scanField struct {
	path     []int
	nullable bool
}

type scanPlan struct {
	scalar      bool
	fields      []scanField // nil path means no destination for the column
	hasNullable bool
}

type scanKey struct {
	typ     reflect.Type
	columns string
}

var scanPlans = mustPlanCache(memo.Config[scanKey, *scanPlan]{Capacity: 1024, Shards: 1})

func planScan(t reflect.Type, columns []string) (*scanPlan, error) {
	key := scanKey{t, strings.Join(columns, "\x00")}
	if cached, found, _ := scanPlans.Get(context.Background(), key); found {
		return cached, nil
	}
	p, err := makeScanPlan(t, columns)
	if err != nil {
		return nil, err
	}
	scanPlans.Set(key, p)
	return p, nil
}

type namedField struct {
	column string
	scanField
}

func collectScanFields(t reflect.Type, path []int, prefix string, nullable bool, active map[reflect.Type]bool, out *[]namedField) error {
	if active[t] {
		return classify(ErrInvalid, fmt.Errorf("recursive result field %q of type %s", strings.TrimSuffix(prefix, "__"), t))
	}
	active[t] = true
	defer delete(active, t)
	return walkFields(t, path, func(f reflect.StructField, col string, _ []string, path []int) error {
		if rowStruct(f.Type) {
			t := f.Type
			isPointer := t.Kind() == reflect.Pointer
			for t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			return collectScanFields(t, path, prefix+col+"__", nullable || isPointer, active, out)
		}
		*out = append(*out, namedField{prefix + col, scanField{path, nullable}})
		return nil
	})
}

func makeScanPlan(t reflect.Type, columns []string) (*scanPlan, error) {
	if isScalar(t) {
		if len(columns) != 1 {
			return nil, classify(ErrInvalid, fmt.Errorf("scalar %s requires one result column, got %d", t, len(columns)))
		}
		return &scanPlan{scalar: true}, nil
	}
	if t.Kind() != reflect.Struct {
		return nil, classify(ErrInvalid, fmt.Errorf("unsupported row type %s", t))
	}
	var fields []namedField
	if err := collectScanFields(t, nil, "", false, make(map[reflect.Type]bool), &fields); err != nil {
		return nil, err
	}
	positions := make(map[string]int, len(columns))
	for i, col := range columns {
		key := asciiLower(col)
		if _, exists := positions[key]; exists {
			positions[key] = -1
		} else {
			positions[key] = i
		}
	}
	p := &scanPlan{fields: make([]scanField, len(columns))}
	var missing []string
	for _, field := range fields {
		i, ok := positions[asciiLower(field.column)]
		if !ok {
			missing = append(missing, fmt.Sprintf("%q", field.column))
			continue
		}
		if i < 0 || p.fields[i].path != nil {
			return nil, classify(ErrInvalid, fmt.Errorf("%s: ambiguous column %q", t, field.column))
		}
		p.fields[i] = field.scanField
		p.hasNullable = p.hasNullable || field.nullable
	}
	if len(missing) != 0 {
		return nil, classify(ErrInvalid, fmt.Errorf("%s: result has no column %s", t, strings.Join(missing, ", ")))
	}
	return p, nil
}

type discardColumn struct{}

func (discardColumn) Scan(any) error { return nil }

// nullableColumn delays writing a NULL until the row proves the enclosing
// join exists. A non-NULL sibling allocates that join before finish runs.
type nullableColumn struct {
	row  reflect.Value
	path []int
	null bool
}

func (c *nullableColumn) Scan(src any) error {
	c.null = src == nil
	if c.null {
		return nil
	}
	return sql.ConvertAssign(driver.ScanContext{}, fieldAt(c.row, c.path, true).Addr().Interface(), src)
}

func fieldAt(row reflect.Value, path []int, allocate bool) reflect.Value {
	for _, i := range path {
		for row.Kind() == reflect.Pointer {
			if row.IsNil() {
				if !allocate {
					return reflect.Value{}
				}
				row.Set(reflect.New(row.Type().Elem()))
			}
			row = row.Elem()
		}
		row = row.Field(i)
	}
	return row
}

type rowDecoder struct {
	args     []any
	row      reflect.Value
	nullable []nullableColumn
}

func prepareDecoder(t reflect.Type, rows *sql.Rows, out any) (rowDecoder, error) {
	columns, err := rows.Columns()
	if err != nil {
		return rowDecoder{}, err
	}
	plan, err := planScan(t, columns)
	if err != nil {
		return rowDecoder{}, err
	}
	if plan.scalar {
		return rowDecoder{args: []any{out}}, nil
	}
	d := rowDecoder{args: make([]any, len(columns)), row: reflect.ValueOf(out).Elem()}
	if plan.hasNullable {
		d.nullable = make([]nullableColumn, len(columns))
	}
	for i, f := range plan.fields {
		switch {
		case f.path == nil:
			d.args[i] = discardColumn{}
		case f.nullable:
			d.nullable[i] = nullableColumn{row: d.row, path: f.path}
			d.args[i] = &d.nullable[i]
		default:
			d.args[i] = d.row.FieldByIndex(f.path).Addr().Interface()
		}
	}
	return d, nil
}

func (d rowDecoder) scan(rows *sql.Rows) error {
	if err := rows.Scan(d.args...); err != nil {
		return err
	}
	for _, c := range d.nullable {
		if c.null {
			if field := fieldAt(d.row, c.path, false); field.IsValid() {
				if err := sql.ConvertAssign(driver.ScanContext{}, field.Addr().Interface(), nil); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
