package gocsv

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// DefaultMaxBadRowRatio is the default maximum tolerated fraction of bad
// rows. Above this fraction the whole file is rejected; exactly ten
// percent is still accepted.
const DefaultMaxBadRowRatio = 0.1

// Row-level sentinel errors. Use errors.Is to tell the two structural
// failure modes apart; field type conversion errors keep their original
// error and are not wrapped in either sentinel.
var (
	// ErrRowFieldCount means a row does not carry the same number of
	// fields as the header row (an extra or missing column).
	ErrRowFieldCount = errors.New("csv row has wrong number of fields")
	// ErrMalformedRow means the row could not be parsed as CSV, for
	// example an unterminated quoted field.
	ErrMalformedRow = errors.New("csv row is malformed")
)

// RowError describes a single data row that could not be decoded. Line is
// the 1-based physical line number at which the row starts in the input,
// counting the header as line 1 and counting every physical line of a
// quoted multi-line field. Column is 1-based and 0 when unknown.
type RowError struct {
	Line   int
	Column int
	Err    error
}

func (e *RowError) Error() string {
	if e.Column > 0 {
		return fmt.Sprintf("gocsv: line %d, column %d: %v", e.Line, e.Column, e.Err)
	}
	return fmt.Sprintf("gocsv: line %d: %v", e.Line, e.Err)
}

// Unwrap lets errors.Is reach the wrapped sentinel (ErrRowFieldCount or
// ErrMalformedRow) or the original field conversion error.
func (e *RowError) Unwrap() error { return e.Err }

// BadRowRatioError is returned when the fraction of bad rows reaches the
// configured maximum. No rows are delivered in that case, so a partial
// file can never be consumed as if it were complete.
type BadRowRatioError struct {
	TotalRows int
	BadRows   int
	Ratio     float64
	MaxRatio  float64
}

func (e *BadRowRatioError) Error() string {
	return fmt.Sprintf(
		"gocsv: rejected file: %d bad rows out of %d (%.4f > max %.4f)",
		e.BadRows, e.TotalRows, e.Ratio, e.MaxRatio,
	)
}

// UnmarshalReport summarizes a tolerant decode.
type UnmarshalReport struct {
	// Rows is the total number of data rows seen, good and bad.
	Rows int
	// GoodRows is the number of rows decoded into out.
	GoodRows int
	// BadRows is the number of rows reported in RowErrors.
	BadRows int
	// MaxBadRowRatio is the threshold that was enforced.
	MaxBadRowRatio float64
	// RowErrors holds every skipped row with its physical line number.
	RowErrors []*RowError
}

// BadRowHandler is called for every bad row. Returning true suppresses the
// row, meaning it is neither reported nor counted against the bad row
// ratio; returning false keeps the default reporting behavior.
type BadRowHandler func(*RowError) bool

// TolerantOption configures a tolerant decode.
type TolerantOption func(*tolerantConfig)

type tolerantConfig struct {
	maxBadRowRatio float64
	badRowHandler  BadRowHandler
}

// WithMaxBadRowRatio overrides the default 10% rejection threshold. A value
// of 0 rejects on the first bad row; a value of 1 or more never rejects on
// ratio.
func WithMaxBadRowRatio(ratio float64) TolerantOption {
	return func(c *tolerantConfig) {
		c.maxBadRowRatio = ratio
	}
}

// WithBadRowHandler installs a callback invoked for each bad row with its
// physical line number. Returning true suppresses the row entirely.
func WithBadRowHandler(handler BadRowHandler) TolerantOption {
	return func(c *tolerantConfig) {
		c.badRowHandler = handler
	}
}

// UnmarshalTolerant decodes CSV from in into the slice pointed to by out,
// isolating bad rows instead of failing the whole file.
//
// A row is bad when its field count differs from the header row, when it
// cannot be parsed as CSV, or when a field cannot be converted to the
// target struct type. Only the bad row is dropped; every other row is
// decoded and returned. Each bad row is reported in UnmarshalReport with
// the physical line number it starts on.
//
// When the fraction of bad rows reaches the configured maximum (10% by
// default), a *BadRowRatioError is returned, out is left empty and the
// report still describes every bad row found. A structurally unreadable
// header or an underlying I/O error is returned immediately.
func UnmarshalTolerant(in io.Reader, out interface{}, opts ...TolerantOption) (*UnmarshalReport, error) {
	return unmarshalTolerant(newSimpleDecoderFromReader(in), out, opts...)
}

// UnmarshalStringTolerant is UnmarshalTolerant for a CSV string.
func UnmarshalStringTolerant(in string, out interface{}, opts ...TolerantOption) (*UnmarshalReport, error) {
	return UnmarshalTolerant(strings.NewReader(in), out, opts...)
}

// UnmarshalBytesTolerant is UnmarshalTolerant for CSV bytes.
func UnmarshalBytesTolerant(in []byte, out interface{}, opts ...TolerantOption) (*UnmarshalReport, error) {
	return UnmarshalTolerant(bytes.NewReader(in), out, opts...)
}

// UnmarshalTolerantDecoder is UnmarshalTolerant with a caller-provided
// SimpleDecoder. When the underlying CSV reader is an *encoding/csv.Reader
// its FieldsPerRecord is set to -1 so width mismatches can be handled row
// by row; other readers must be configured leniently themselves. An
// unterminated quote that consumes the rest of the stream is a fatal error.
func UnmarshalTolerantDecoder(decoder SimpleDecoder, out interface{}, opts ...TolerantOption) (*UnmarshalReport, error) {
	return unmarshalTolerant(decoder, out, opts...)
}

func unmarshalTolerant(decoder SimpleDecoder, out interface{}, opts ...TolerantOption) (*UnmarshalReport, error) {
	cfg := tolerantConfig{maxBadRowRatio: DefaultMaxBadRowRatio}
	for _, opt := range opts {
		opt(&cfg)
	}

	outValue, outType := getConcreteReflectValueAndType(out)
	if outType.Kind() != reflect.Slice {
		return nil, fmt.Errorf("gocsv: tolerant unmarshal only supports slices, got %s", outType.String())
	}
	outInnerWasPointer, outInnerType := getConcreteContainerInnerType(outType)
	if err := ensureOutInnerType(outInnerType); err != nil {
		return nil, err
	}
	outInnerStructInfo := getStructInfo(outInnerType)
	if outInnerStructInfo.Err != nil {
		return nil, outInnerStructInfo.Err
	}
	if len(outInnerStructInfo.Fields) == 0 {
		return nil, ErrNoStructTags
	}

	if std, ok := decoder.(csvDecoder).CSVReader.(*csv.Reader); ok {
		std.FieldsPerRecord = -1
	}

	report := &UnmarshalReport{MaxBadRowRatio: cfg.maxBadRowRatio}

	headerRow, err := decoder.GetCSVRow()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrEmptyCSVFile
		}
		return nil, err
	}
	if len(headerRow) == 0 {
		return nil, ErrEmptyCSVFile
	}
	headers := normalizeHeaders(headerRow)
	headerWidth := len(headers)

	csvHeadersLabels := make(map[int]*fieldInfo, len(outInnerStructInfo.Fields))
	headerCount := map[string]int{}
	for i, csvColumnHeader := range headers {
		curHeaderCount := headerCount[csvColumnHeader]
		if fieldInfo := getCSVFieldPosition(csvColumnHeader, outInnerStructInfo, curHeaderCount); fieldInfo != nil {
			csvHeadersLabels[i] = fieldInfo
			if ShouldAlignDuplicateHeadersWithStructFieldOrder {
				curHeaderCount++
				headerCount[csvColumnHeader] = curHeaderCount
			}
		}
	}

	// The header occupies physical line 1; this tracks the start line of
	// the record currently being read.
	currentLine := 1
	// Decode into a fresh slice so reused output slices never mix old and
	// new rows. Capacity is retained, only the length is reset.
	outValue.SetLen(0)

	for {
		line, readErr := decoder.GetCSVRow()
		if errors.Is(readErr, io.EOF) {
			break
		}
		report.Rows++

		if readErr != nil {
			var parseErr *csv.ParseError
			if !errors.As(readErr, &parseErr) {
				return nil, readErr
			}
			// ErrQuote means a quoted field never closed, which consumes
			// the remainder of the stream: every following row would be
			// lost. It is fatal so good rows can never be silently dropped.
			// ErrBareQuote (a quote in an unquoted field) resynchronizes at
			// the next record boundary and is treated as a skippable row.
			if errors.Is(readErr, csv.ErrQuote) {
				outValue.SetLen(0)
				return report, readErr
			}
			reason := ErrMalformedRow
			if errors.Is(readErr, csv.ErrFieldCount) {
				reason = ErrRowFieldCount
			}
			rowErr := &RowError{Line: parseErr.Line, Column: parseErr.Column, Err: reason}
			reportBadRow(cfg, report, rowErr)
			// Trust the parser's physical line; the next successfully read
			// record starts on the following physical line.
			currentLine = parseErr.Line
			continue
		}

		dataLine := currentLine + 1
		currentLine += spannedPhysicalLines(line)

		if len(line) != headerWidth {
			rowErr := &RowError{Line: dataLine, Err: ErrRowFieldCount}
			reportBadRow(cfg, report, rowErr)
			continue
		}

		outInner := createNewOutInner(outInnerWasPointer, outInnerType)
		objectIface := outInner.Interface()
		if !outInnerWasPointer {
			objectIface = outInner.Addr().Interface()
		}
		fieldTypeUnmarshallerWithKeys, withFieldsOK := objectIface.(TypeUnmarshalCSVWithFields)

		var rowErr *RowError
		for j, csvColumnContent := range line {
			if withFieldsOK {
				if err := fieldTypeUnmarshallerWithKeys.UnmarshalCSVWithFields(headers[j], csvColumnContent); err != nil {
					rowErr = &RowError{Line: dataLine, Column: j + 1, Err: err}
					break
				}
				continue
			}
			fieldInfo, ok := csvHeadersLabels[j]
			if !ok {
				continue
			}
			value := csvColumnContent
			if value == "" {
				value = fieldInfo.defaultValue
			}
			if err := setInnerField(&outInner, outInnerWasPointer, fieldInfo.IndexChain, value, fieldInfo.omitEmpty); err != nil {
				rowErr = &RowError{Line: dataLine, Column: j + 1, Err: err}
				break
			}
		}

		if rowErr != nil {
			reportBadRow(cfg, report, rowErr)
			continue
		}

		outValue.Set(reflect.Append(outValue, outInner))
		report.GoodRows++
	}

	// The total row count is only known once the whole file has been read,
	// so the ratio is enforced on the final counts. A rejected file exposes
	// no rows at all rather than a partial picture.
	if badRatioReached(report, cfg.maxBadRowRatio) {
		outValue.SetLen(0)
		return report, ratioError(report, cfg)
	}
	return report, nil
}

// reportBadRow records a bad row unless the handler suppresses it.
func reportBadRow(cfg tolerantConfig, report *UnmarshalReport, rowErr *RowError) {
	if cfg.badRowHandler != nil && cfg.badRowHandler(rowErr) {
		return
	}
	report.RowErrors = append(report.RowErrors, rowErr)
	report.BadRows = len(report.RowErrors)
}

func badRatioReached(report *UnmarshalReport, maxRatio float64) bool {
	if report.Rows == 0 || maxRatio >= 1 {
		return false
	}
	return float64(report.BadRows)/float64(report.Rows) > maxRatio
}

func ratioError(report *UnmarshalReport, cfg tolerantConfig) error {
	return &BadRowRatioError{
		TotalRows: report.Rows,
		BadRows:   report.BadRows,
		Ratio:     float64(report.BadRows) / float64(report.Rows),
		MaxRatio:  cfg.maxBadRowRatio,
	}
}

// spannedPhysicalLines returns how many physical lines a decoded record
// occupies. encoding/csv turns every record-terminating line break and
// every line break inside a quoted field into '\n', so counting those in
// the decoded fields reproduces the parser's physical line arithmetic.
func spannedPhysicalLines(record []string) int {
	lines := 1
	for _, field := range record {
		for _, r := range field {
			if r == '\n' {
				lines++
			}
		}
	}
	return lines
}
