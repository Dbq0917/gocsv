package gocsv

import (
	"encoding/csv"
	"errors"
	"fmt"
	"reflect"
)

// Unmarshaller is a CSV to struct unmarshaller.
type Unmarshaller struct {
	reader                 *csv.Reader
	Headers                []string
	fieldInfoMap           []*fieldInfo
	MismatchedHeaders      []string
	MismatchedStructFields []string
	outType                reflect.Type
	out                    interface{}
	rowErrHandler          RowErrorHandler
	line                   int
}

// NewUnmarshaller creates an unmarshaller from a csv.Reader and a struct.
func NewUnmarshaller(reader *csv.Reader, out interface{}) (*Unmarshaller, error) {
	headers, err := reader.Read()
	if err != nil {
		return nil, err
	}
	headers = normalizeHeaders(headers)

	um := &Unmarshaller{reader: reader, outType: reflect.TypeOf(out)}
	err = validate(um, out, headers)
	if err != nil {
		return nil, err
	}
	return um, nil
}

// NewUnmarshallerWithRowErrors creates an Unmarshaller whose Read method skips
// records containing unparseable cells and reports each skipped record, with
// line/column/header/original value details, to rowErrHandler.
func NewUnmarshallerWithRowErrors(reader *csv.Reader, out interface{}, rowErrHandler RowErrorHandler) (*Unmarshaller, error) {
	um, err := NewUnmarshaller(reader, out)
	if err != nil {
		return nil, err
	}
	um.rowErrHandler = rowErrHandler
	return um, nil
}

// Read returns an interface{} whose runtime type is the same as the struct that
// was used to create the Unmarshaller.
func (um *Unmarshaller) Read() (interface{}, error) {
	for {
		row, err := um.reader.Read()
		if err != nil {
			return nil, err
		}
		um.line++
		value, err := um.unmarshalRow(row, nil)
		if err != nil && um.rowErrHandler != nil && errors.Is(err, errRowSkipped) {
			continue
		}
		return value, err
	}
}

// ReadUnmatched is same as Read(), but returns a map of the columns that didn't match a field in the struct
func (um *Unmarshaller) ReadUnmatched() (interface{}, map[string]string, error) {
	for {
		row, err := um.reader.Read()
		if err != nil {
			return nil, nil, err
		}
		um.line++
		unmatched := make(map[string]string)
		value, err := um.unmarshalRow(row, unmatched)
		if err != nil && um.rowErrHandler != nil && errors.Is(err, errRowSkipped) {
			continue
		}
		return value, unmatched, err
	}
}

// validate ensures that a struct was used to create the Unmarshaller, and validates
// CSV headers against the CSV tags in the struct.
func validate(um *Unmarshaller, s interface{}, headers []string) error {
	concreteType := reflect.TypeOf(s)
	if concreteType.Kind() == reflect.Ptr {
		concreteType = concreteType.Elem()
	}
	if err := ensureOutInnerType(concreteType); err != nil {
		return err
	}
	structInfo := getStructInfo(concreteType) // Get struct info to get CSV annotations.
	if structInfo.Err != nil {
		return structInfo.Err
	}
	if len(structInfo.Fields) == 0 {
		return ErrNoStructTags
	}
	csvHeadersLabels := make([]*fieldInfo, len(headers)) // Used to store the corresponding header <-> position in CSV
	headerCount := map[string]int{}
	for i, csvColumnHeader := range headers {
		curHeaderCount := headerCount[csvColumnHeader]
		if fieldInfo := getCSVFieldPosition(csvColumnHeader, structInfo, curHeaderCount); fieldInfo != nil {
			csvHeadersLabels[i] = fieldInfo
			if ShouldAlignDuplicateHeadersWithStructFieldOrder {
				curHeaderCount++
				headerCount[csvColumnHeader] = curHeaderCount
			}
		}
	}

	if FailIfDoubleHeaderNames {
		if err := maybeDoubleHeaderNames(headers); err != nil {
			return err
		}
	}

	um.Headers = headers
	um.fieldInfoMap = csvHeadersLabels
	um.MismatchedHeaders = mismatchHeaderFields(structInfo.Fields, headers)
	um.MismatchedStructFields = mismatchStructFields(structInfo.Fields, headers)
	um.out = s
	return nil
}

// unmarshalRow converts a CSV row to a struct, based on CSV struct tags.
// If unmatched is non nil, it is populated with any columns that don't map to a struct field
func (um *Unmarshaller) unmarshalRow(row []string, unmatched map[string]string) (interface{}, error) {
	isPointer := false
	concreteOutType := um.outType
	if um.outType.Kind() == reflect.Ptr {
		isPointer = true
		concreteOutType = concreteOutType.Elem()
	}
	outValue := createNewOutInner(isPointer, concreteOutType)
	var rowErr *RowError
	line := um.line + 1 // header occupies line 1
	for j, csvColumnContent := range row {
		if j < len(um.fieldInfoMap) && um.fieldInfoMap[j] != nil {
			fieldInfo := um.fieldInfoMap[j]
			value := csvColumnContent
			if value == "" {
				value = fieldInfo.defaultValue
			}
			if err := setInnerField(&outValue, isPointer, fieldInfo.IndexChain, value, fieldInfo.omitEmpty); err != nil { // Set field of struct
				if um.rowErrHandler == nil {
					return nil, fmt.Errorf("cannot assign field at %v to %s through index chain %v: %v", j, outValue.Type(), fieldInfo.IndexChain, err)
				}
				header := um.Headers[j]
				rowErr = appendFieldError(rowErr, line, j+1, header, fieldInfo.getFirstKey(), csvColumnContent, err)
			}
		} else if unmatched != nil && j < len(um.Headers) {
			unmatched[um.Headers[j]] = csvColumnContent
		}
	}
	if rowErr != nil {
		if handlerErr := um.rowErrHandler(rowErr); handlerErr != nil {
			return nil, handlerErr
		}
		// Signal the caller that this record was skipped without exposing a
		// partially decoded struct.
		return nil, errRowSkipped
	}
	return outValue.Interface(), nil
}

// errRowSkipped marks a record that failed validation and was reported through
// the row error handler; Read automatically advances to the next record.
var errRowSkipped = errors.New("row skipped due to invalid field(s)")

// RenormalizeHeaders will remap the header names based on the headerNormalizer.
// This can be used to map a CSV to a struct where the CSV header names do not match in the file but a mapping is known
func (um *Unmarshaller) RenormalizeHeaders(headerNormalizer func([]string) []string) error {
	headers := um.Headers
	if headerNormalizer != nil {
		headers = headerNormalizer(headers)
	}
	err := validate(um, um.out, headers)
	if err != nil {
		return err
	}

	return nil
}
