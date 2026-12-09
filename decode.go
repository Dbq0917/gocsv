package gocsv

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"reflect"
)

var (
	ErrUnmatchedStructTags = errors.New("unmatched struct tags")
	ErrDoubleHeaderNames   = errors.New("double header names")
)

// Decoder .
type Decoder interface {
	GetCSVRows() ([][]string, error)
}

// SimpleDecoder .
type SimpleDecoder interface {
	GetCSVRow() ([]string, error)
	GetCSVRows() ([][]string, error)
}

type CSVReader interface {
	Read() ([]string, error)
	ReadAll() ([][]string, error)
}

type csvDecoder struct {
	CSVReader
}

func newSimpleDecoderFromReader(r io.Reader) SimpleDecoder {
	return csvDecoder{getCSVReader(r)}
}

var (
	ErrEmptyCSVFile = errors.New("empty csv file given")
	ErrNoStructTags = errors.New("no csv struct tags found")
)

// NewSimpleDecoderFromCSVReader creates a SimpleDecoder, which may be passed
// to the UnmarshalDecoder* family of functions, from a CSV reader. Note that
// encoding/csv.Reader implements CSVReader, so you can pass one of those
// directly here.
func NewSimpleDecoderFromCSVReader(r CSVReader) SimpleDecoder {
	return csvDecoder{r}
}

func (c csvDecoder) GetCSVRows() ([][]string, error) {
	return c.ReadAll()
}

func (c csvDecoder) GetCSVRow() ([]string, error) {
	return c.Read()
}

func mismatchStructFields(structInfo []fieldInfo, headers []string) []string {
	missing := make([]string, 0)
	if len(structInfo) == 0 {
		return missing
	}

	headerMap := make(map[string]struct{}, len(headers))
	for idx := range headers {
		headerMap[headers[idx]] = struct{}{}
	}

	for _, info := range structInfo {
		found := false
		for _, key := range info.keys {
			if _, ok := headerMap[key]; ok {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, info.keys...)
		}
	}
	return missing
}

func mismatchHeaderFields(structInfo []fieldInfo, headers []string) []string {
	missing := make([]string, 0)
	if len(headers) == 0 {
		return missing
	}

	keyMap := make(map[string]struct{})
	for _, info := range structInfo {
		for _, key := range info.keys {
			keyMap[key] = struct{}{}
		}
	}

	for _, header := range headers {
		if _, ok := keyMap[header]; !ok {
			missing = append(missing, header)
		}
	}
	return missing
}

func maybeMissingStructFields(structInfo []fieldInfo, headers []string) error {
	missing := mismatchStructFields(structInfo, headers)
	if len(missing) != 0 {
		return fmt.Errorf("found unmatched struct field with tags %v, %w", missing, ErrUnmatchedStructTags)
	}
	return nil
}

// Check that no header name is repeated twice
func maybeDoubleHeaderNames(headers []string) error {
	headerMap := make(map[string]bool, len(headers))
	for _, v := range headers {
		if _, ok := headerMap[v]; ok {
			return fmt.Errorf("repeated header name: %v, %w", v, ErrDoubleHeaderNames)
		}
		headerMap[v] = true
	}
	return nil
}

// apply normalizer func to headers
func normalizeHeaders(headers []string) []string {
	out := make([]string, len(headers))
	for i, h := range headers {
		out[i] = normalizeName(h)
	}
	return out
}

// convertTo converts multipart file to io.Reader
func convertTo(file *multipart.File) io.Reader {
	return io.Reader(*file)
}

func readTo(decoder Decoder, out interface{}) error {
	return readToWithErrorHandler(decoder, nil, out)
}

// decodeOptions controls how a decode loop reacts to cells that cannot be
// converted. The legacy error handler keeps the historical abort/continue
// semantics; rowErrHandler instead collects every bad cell of a record into a
// RowError, skips that record and keeps decoding the remaining rows.
type decodeOptions struct {
	errHandler    ErrorHandler
	rowErrHandler RowErrorHandler
}

// headerLabel records the mapping between a CSV column and the struct field it
// populates, keeping the original header text for error reporting.
type headerLabel struct {
	field  *fieldInfo
	header string
}

// buildHeaderLabels resolves every CSV column to its struct field. Columns
// without a matching field are left as nil entries.
func buildHeaderLabels(headers []string, structInfo *structInfo) map[int]headerLabel {
	labels := make(map[int]headerLabel, len(structInfo.Fields))
	headerCount := map[string]int{}
	for i, csvColumnHeader := range headers {
		curHeaderCount := headerCount[csvColumnHeader]
		if fieldInfo := getCSVFieldPosition(csvColumnHeader, structInfo, curHeaderCount); fieldInfo != nil {
			labels[i] = headerLabel{field: fieldInfo, header: headers[i]}
			if ShouldAlignDuplicateHeadersWithStructFieldOrder {
				curHeaderCount++
				headerCount[csvColumnHeader] = curHeaderCount
			}
		}
	}
	return labels
}

// decodeRow fills outInner from csvRow. When rowErrHandler is configured, every
// unparseable cell is reported as a FieldError and the caller can skip the
// whole record while the rest of the file keeps decoding. Otherwise the legacy
// *csv.ParseError and ErrorHandler behavior is preserved.
func decodeRow(csvRow []string, headers []string, labels map[int]headerLabel,
	outInner *reflect.Value, outInnerWasPointer bool, line int, opts decodeOptions) (rowErr *RowError, fatal error) {

	objectIface := outInner.Interface()
	if !outInnerWasPointer {
		objectIface = outInner.Addr().Interface()
	}
	fieldTypeUnmarshallerWithKeys, withFieldsOK := objectIface.(TypeUnmarshalCSVWithFields)

	for j, csvColumnContent := range csvRow {
		if withFieldsOK {
			// Extra columns have no header to pass to the custom unmarshaler.
			if j >= len(headers) {
				continue
			}
			if err := fieldTypeUnmarshallerWithKeys.UnmarshalCSVWithFields(headers[j], csvColumnContent); err != nil {
				if opts.rowErrHandler != nil {
					rowErr = appendFieldError(rowErr, line, j+1, headers[j], headers[j], csvColumnContent, err)
					continue
				}
				parseError := parseFieldError(err, line, j+1)
				if opts.errHandler == nil || !opts.errHandler(parseError) {
					return nil, parseError
				}
			}
			continue
		}

		label, ok := labels[j] // Position found accordingly to header name
		if !ok {
			continue
		}
		fieldInfo := label.field
		value := csvColumnContent
		if value == "" {
			value = fieldInfo.defaultValue
		}
		if err := setInnerField(outInner, outInnerWasPointer, fieldInfo.IndexChain, value, fieldInfo.omitEmpty); err != nil {
			if opts.rowErrHandler != nil {
				rowErr = appendFieldError(rowErr, line, j+1, label.header, fieldInfo.getFirstKey(), csvColumnContent, err)
				continue
			}
			parseError := parseFieldError(err, line, j+1)
			if opts.errHandler == nil || !opts.errHandler(parseError) {
				return nil, parseError
			}
		}
	}

	if rowErr != nil && opts.rowErrHandler != nil {
		if handlerErr := opts.rowErrHandler(rowErr); handlerErr != nil {
			return rowErr, handlerErr
		}
	}
	return rowErr, nil
}

func appendFieldError(rowErr *RowError, line, column int, header, field, value string, err error) *RowError {
	if rowErr == nil {
		rowErr = &RowError{Line: line}
	}
	rowErr.Fields = append(rowErr.Fields, asFieldError(err, line, column, header, field, value))
	return rowErr
}

func readToWithErrorHandler(decoder Decoder, errHandler ErrorHandler, out interface{}) error {
	return readToWithOptions(decoder, decodeOptions{errHandler: errHandler}, out)
}

func readToWithRowErrors(decoder Decoder, rowErrHandler RowErrorHandler, out interface{}) error {
	return readToWithOptions(decoder, decodeOptions{rowErrHandler: rowErrHandler}, out)
}

func readToWithOptions(decoder Decoder, opts decodeOptions, out interface{}) error {
	outValue, outType := getConcreteReflectValueAndType(out) // Get the concrete type (not pointer) (Slice<?> or Array<?>)
	if err := ensureOutType(outType); err != nil {
		return err
	}
	outInnerWasPointer, outInnerType := getConcreteContainerInnerType(outType) // Get the concrete inner type (not pointer) (Container<"?">)
	if err := ensureOutInnerType(outInnerType); err != nil {
		return err
	}
	csvRows, err := decoder.GetCSVRows() // Get the CSV csvRows
	if err != nil {
		return err
	}
	if len(csvRows) == 0 {
		return ErrEmptyCSVFile
	}
	if err := ensureOutCapacity(&outValue, len(csvRows)); err != nil { // Ensure the container is big enough to hold the CSV content
		return err
	}
	outInnerStructInfo := getStructInfo(outInnerType) // Get the inner struct info to get CSV annotations
	if outInnerStructInfo.Err != nil {
		return outInnerStructInfo.Err
	}
	if len(outInnerStructInfo.Fields) == 0 {
		return ErrNoStructTags
	}

	headers := normalizeHeaders(csvRows[0])
	body := csvRows[1:]

	csvHeadersLabels := buildHeaderLabels(headers, outInnerStructInfo)

	if FailIfUnmatchedStructTags {
		if err := maybeMissingStructFields(outInnerStructInfo.Fields, headers); err != nil {
			return err
		}
	}
	if FailIfDoubleHeaderNames {
		if err := maybeDoubleHeaderNames(headers); err != nil {
			return err
		}
	}

	validRows := 0
	for i, csvRow := range body {
		outInner := createNewOutInner(outInnerWasPointer, outInnerType)
		line := i + 2 // account for the header row and 0-based indexing
		rowErr, fatal := decodeRow(csvRow, headers, csvHeadersLabels, &outInner, outInnerWasPointer, line, opts)
		if fatal != nil {
			return fatal
		}
		if rowErr != nil {
			// Invalid record: skip it entirely so no half-decoded or zero row leaks.
			continue
		}
		outValue.Index(validRows).Set(outInner)
		validRows++
	}
	if outValue.Kind() == reflect.Slice && outValue.Len() != validRows {
		outValue.SetLen(validRows)
	}
	return nil
}

func readEach(decoder SimpleDecoder, errHandler ErrorHandler, c interface{}) error {
	return readEachWithOptions(decoder, decodeOptions{errHandler: errHandler}, c)
}

func readEachWithRowErrors(decoder SimpleDecoder, rowErrHandler RowErrorHandler, c interface{}) error {
	return readEachWithOptions(decoder, decodeOptions{rowErrHandler: rowErrHandler}, c)
}

func readEachWithOptions(decoder SimpleDecoder, opts decodeOptions, c interface{}) error {
	outValue, outType := getConcreteReflectValueAndType(c) // Get the concrete type (not pointer)
	if outType.Kind() != reflect.Chan {
		return fmt.Errorf("cannot use %v with type %s, only channel supported", c, outType)
	}
	defer outValue.Close()

	headers, err := decoder.GetCSVRow()
	if err != nil {
		return err
	}
	headers = normalizeHeaders(headers)

	outInnerWasPointer, outInnerType := getConcreteContainerInnerType(outType) // Get the concrete inner type (not pointer) (Container<"?">)
	if err := ensureOutInnerType(outInnerType); err != nil {
		return err
	}
	outInnerStructInfo := getStructInfo(outInnerType) // Get the inner struct info to get CSV annotations
	if outInnerStructInfo.Err != nil {
		return outInnerStructInfo.Err
	}
	if len(outInnerStructInfo.Fields) == 0 {
		return ErrNoStructTags
	}
	csvHeadersLabels := buildHeaderLabels(headers, outInnerStructInfo)
	if err := maybeMissingStructFields(outInnerStructInfo.Fields, headers); err != nil {
		if FailIfUnmatchedStructTags {
			return err
		}
	}
	if FailIfDoubleHeaderNames {
		if err := maybeDoubleHeaderNames(headers); err != nil {
			return err
		}
	}

	i := 0
	for {
		line, err := decoder.GetCSVRow()
		if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		outInner := createNewOutInner(outInnerWasPointer, outInnerType)
		rowErr, fatal := decodeRow(line, headers, csvHeadersLabels, &outInner, outInnerWasPointer, i+2, opts)
		if fatal != nil {
			return fatal
		}
		if rowErr != nil {
			// Bad record: do not send a partially decoded value downstream.
			i++
			continue
		}

		outValue.Send(outInner)
		i++
	}
	return nil
}

func readEachWithoutHeaders(decoder SimpleDecoder, c interface{}) error {
	outValue, outType := getConcreteReflectValueAndType(c) // Get the concrete type (not pointer) (Slice<?> or Array<?>)
	if err := ensureOutType(outType); err != nil {
		return err
	}
	defer outValue.Close()

	outInnerWasPointer, outInnerType := getConcreteContainerInnerType(outType) // Get the concrete inner type (not pointer) (Container<"?">)
	if err := ensureOutInnerType(outInnerType); err != nil {
		return err
	}
	outInnerStructInfo := getStructInfo(outInnerType) // Get the inner struct info to get CSV annotations
	if outInnerStructInfo.Err != nil {
		return outInnerStructInfo.Err
	}
	if len(outInnerStructInfo.Fields) == 0 {
		return ErrNoStructTags
	}

	i := 0
	for {
		line, err := decoder.GetCSVRow()
		if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		outInner := createNewOutInner(outInnerWasPointer, outInnerType)
		for j, csvColumnContent := range line {
			if j >= len(outInnerStructInfo.Fields) {
				break
			}
			fieldInfo := outInnerStructInfo.Fields[j]
			if err := setInnerField(&outInner, outInnerWasPointer, fieldInfo.IndexChain, csvColumnContent, fieldInfo.omitEmpty); err != nil { // Set field of struct
				return &csv.ParseError{
					Line:   i + 1,
					Column: j + 1,
					Err:    err,
				}
			}
		}
		outValue.Send(outInner)
		i++
	}
	return nil
}

func readToWithoutHeaders(decoder Decoder, out interface{}) error {
	outValue, outType := getConcreteReflectValueAndType(out) // Get the concrete type (not pointer) (Slice<?> or Array<?>)
	if err := ensureOutType(outType); err != nil {
		return err
	}
	outInnerWasPointer, outInnerType := getConcreteContainerInnerType(outType) // Get the concrete inner type (not pointer) (Container<"?">)
	if err := ensureOutInnerType(outInnerType); err != nil {
		return err
	}
	csvRows, err := decoder.GetCSVRows() // Get the CSV csvRows
	if err != nil {
		return err
	}
	if len(csvRows) == 0 {
		return ErrEmptyCSVFile
	}
	if err := ensureOutCapacity(&outValue, len(csvRows)+1); err != nil { // Ensure the container is big enough to hold the CSV content
		return err
	}
	outInnerStructInfo := getStructInfo(outInnerType) // Get the inner struct info to get CSV annotations
	if outInnerStructInfo.Err != nil {
		return outInnerStructInfo.Err
	}
	if len(outInnerStructInfo.Fields) == 0 {
		return ErrNoStructTags
	}

	for i, csvRow := range csvRows {
		outInner := createNewOutInner(outInnerWasPointer, outInnerType)
		for j, csvColumnContent := range csvRow {
			if j >= len(outInnerStructInfo.Fields) {
				break
			}
			fieldInfo := outInnerStructInfo.Fields[j]
			if err := setInnerField(&outInner, outInnerWasPointer, fieldInfo.IndexChain, csvColumnContent, fieldInfo.omitEmpty); err != nil { // Set field of struct
				return &csv.ParseError{
					Line:   i + 1,
					Column: j + 1,
					Err:    err,
				}
			}
		}
		outValue.Index(i).Set(outInner)
	}

	return nil
}

// Check if the outType is an array or a slice
func ensureOutType(outType reflect.Type) error {
	switch outType.Kind() {
	case reflect.Slice:
		fallthrough
	case reflect.Chan:
		fallthrough
	case reflect.Array:
		return nil
	}
	return fmt.Errorf("cannot use " + outType.String() + ", only slice or array supported")
}

// Check if the outInnerType is of type struct
func ensureOutInnerType(outInnerType reflect.Type) error {
	switch outInnerType.Kind() {
	case reflect.Struct:
		return nil
	}
	return fmt.Errorf("cannot use " + outInnerType.String() + ", only struct supported")
}

func ensureOutCapacity(out *reflect.Value, csvLen int) error {
	switch out.Kind() {
	case reflect.Array:
		if out.Len() < csvLen-1 { // Array is not big enough to hold the CSV content (arrays are not addressable)
			return fmt.Errorf("array capacity problem: cannot store %d %s in %s", csvLen-1, out.Type().Elem().String(), out.Type().String())
		}
	case reflect.Slice:
		if !out.CanAddr() && out.Len() < csvLen-1 { // Slice is not big enough tho hold the CSV content and is not addressable
			return fmt.Errorf("slice capacity problem and is not addressable (did you forget &?)")
		} else if out.CanAddr() && out.Len() < csvLen-1 {
			out.Set(reflect.MakeSlice(out.Type(), csvLen-1, csvLen-1)) // Slice is not big enough, so grows it
		} else if out.CanAddr() && out.Len() > csvLen-1 {
			zero := reflect.Zero(out.Type().Elem())
			for i := csvLen - 1; i < out.Len(); i++ {
				out.Index(i).Set(zero)
			}
			out.SetLen(csvLen - 1)
		}
	}
	return nil
}

func getCSVFieldPosition(key string, structInfo *structInfo, curHeaderCount int) *fieldInfo {
	matchedFieldCount := 0
	for _, field := range structInfo.Fields {
		if field.matchesKey(key) {
			if matchedFieldCount >= curHeaderCount {
				return &field
			}
			matchedFieldCount++
		}
	}
	// Fallback: headers may differ only in case (ID vs id). Rescuing them here
	// prevents an entire numeric column from staying at its zero value without
	// any error. Exact matches above always win over this fallback.
	matchedFieldCount = 0
	for _, field := range structInfo.Fields {
		if field.matchesKeyFold(key) {
			if matchedFieldCount >= curHeaderCount {
				return &field
			}
			matchedFieldCount++
		}
	}
	return nil
}

func createNewOutInner(outInnerWasPointer bool, outInnerType reflect.Type) reflect.Value {
	if outInnerWasPointer {
		return reflect.New(outInnerType)
	}
	return reflect.New(outInnerType).Elem()
}

func setInnerField(outInner *reflect.Value, outInnerWasPointer bool, index []int, value string, omitEmpty bool) error {
	oi := *outInner
	if outInnerWasPointer {
		// initialize nil pointer
		if oi.IsNil() {
			// Allocate the traversal path independently of leaf omitempty rules.
			oi.Set(reflect.New(oi.Type().Elem()))
		}
		oi = outInner.Elem()
	}

	if oi.Kind() == reflect.Slice || oi.Kind() == reflect.Array {
		i := index[0]

		// grow slice when needed
		if i >= oi.Cap() {
			newcap := oi.Cap() + oi.Cap()/2
			if newcap < 4 {
				newcap = 4
			}
			if newcap < i+1 {
				newcap = i + 1
			}
			newoi := reflect.MakeSlice(oi.Type(), oi.Len(), newcap)
			reflect.Copy(newoi, oi)
			oi.Set(newoi)
		}
		if i >= oi.Len() {
			oi.SetLen(i + 1)
		}

		item := oi.Index(i)
		if len(index) > 1 {
			return setInnerField(&item, false, index[1:], value, omitEmpty)
		}
		return setField(item, value, omitEmpty)
	}

	// because pointers can be nil need to recurse one index at a time and perform nil check
	if len(index) > 1 {
		nextField := oi.Field(index[0])
		return setInnerField(&nextField, nextField.Kind() == reflect.Ptr, index[1:], value, omitEmpty)
	}
	return setField(oi.FieldByIndex(index), value, omitEmpty)
}
