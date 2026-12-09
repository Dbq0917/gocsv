package gocsv

import (
	"encoding/csv"
	"fmt"
	"strings"
)

// FieldError describes a single CSV cell that could not be converted into a
// struct field. It carries everything needed to locate the cell in the source
// file and to reproduce the problem: the file line, the column number and
// header name, the field it was meant to populate, and the original cell text.
type FieldError struct {
	// Line is the 1-based line number in the CSV file, counting the header row.
	Line int
	// Column is the 1-based column number in the record.
	Column int
	// Header is the column header as found in the header row.
	Header string
	// Field is the normalized CSV tag of the struct field the cell maps to.
	Field string
	// Value is the original, unmodified cell text.
	Value string
	// Err is the conversion error returned while decoding the cell.
	Err error
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("line %d, column %d (%q): cannot parse %q into field %q: %v",
		e.Line, e.Column, e.Header, e.Value, e.Field, e.Err)
}

// Unwrap exposes the underlying conversion error so errors.Is and errors.As
// keep working, for example with strconv.ErrSyntax.
func (e *FieldError) Unwrap() error {
	return e.Err
}

// RowError collects every bad cell in a single record. A record that produces
// one or more FieldErrors is skipped as a whole instead of being partially or
// silently decoded, while the other records in the same file are still decoded.
type RowError struct {
	// Line is the 1-based line number of the record in the CSV file.
	Line int
	// Fields holds one entry per cell that failed to decode, in column order.
	Fields []*FieldError
}

func (e *RowError) Error() string {
	parts := make([]string, len(e.Fields))
	for i, fe := range e.Fields {
		parts[i] = fe.Error()
	}
	return fmt.Sprintf("row at line %d skipped due to %d invalid field(s): %s",
		e.Line, len(e.Fields), strings.Join(parts, "; "))
}

// Unwrap returns the first underlying field error, allowing errors.Is/As to
// reach the original conversion error.
func (e *RowError) Unwrap() error {
	if len(e.Fields) == 0 {
		return nil
	}
	return e.Fields[0].Err
}

// RowErrorHandler is invoked once per record that contains one or more cells
// that cannot be decoded. The invalid record is skipped regardless of the
// return value; valid records keep being decoded. Returning an error aborts the
// whole decode and that error is returned to the caller.
type RowErrorHandler func(*RowError) error

// asFieldError enriches a conversion error with cell location information.
// ParseErrors produced inside the legacy paths stay untouched.
func asFieldError(err error, line, column int, header, field, value string) *FieldError {
	return &FieldError{
		Line:   line,
		Column: column,
		Header: header,
		Field:  field,
		Value:  value,
		Err:    err,
	}
}

// parseFieldError preserves the legacy *csv.ParseError shape used by the
// standard error handler paths.
func parseFieldError(err error, line, column int) *csv.ParseError {
	return &csv.ParseError{
		Line:   line,
		Column: column,
		Err:    err,
	}
}
