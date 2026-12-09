package cask

import (
	"database/sql/driver"
	"encoding/json/v2"
	"fmt"
)

// JSON stores V as a JSON document encoded with encoding/json/v2.
type JSON[T any] struct{ V T }

// Value encodes V as JSON for database/sql.
func (j JSON[T]) Value() (driver.Value, error) {
	data, err := json.Marshal(j.V)
	if err != nil {
		return nil, wrap("encode", "", classify(ErrInvalid, err))
	}
	return string(data), nil
}

// Scan decodes a JSON string or byte slice. SQL NULL clears V.
func (j *JSON[T]) Scan(src any) error {
	var value T
	var data []byte
	switch v := src.(type) {
	case nil:
		j.V = value
		return nil
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		return wrap("scan", "", classify(ErrInvalid, fmt.Errorf("invalid JSON source %T", v)))
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return wrap("scan", "", classify(ErrInvalid, err))
	}
	j.V = value
	return nil
}
