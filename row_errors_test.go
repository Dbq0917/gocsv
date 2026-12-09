package gocsv

import (
	"encoding/csv"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
)

type deliveryItem struct {
	ID    string `csv:"id"`
	QTY   int    `csv:"qty"`
	PRICE int    `csv:"price"`
}

// TestRowErrorsUppercaseHeaders verifies that headers exported in a different
// case (ID/QTY/PRICE vs id/qty/price) still map to the struct fields instead of
// silently leaving an entire numeric column at its zero value.
func TestRowErrorsUppercaseHeaders(t *testing.T) {
	in := "ID,QTY,PRICE\nA001,10,25\nA002,7,99\n"

	var rows []deliveryItem
	errs := 0
	err := UnmarshalStringWithRowErrors(in, func(re *RowError) error {
		errs++
		return nil
	}, &rows)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if errs != 0 {
		t.Fatalf("expected no row errors, got %d", errs)
	}
	want := []deliveryItem{
		{ID: "A001", QTY: 10, PRICE: 25},
		{ID: "A002", QTY: 7, PRICE: 99},
	}
	if len(rows) != len(want) {
		t.Fatalf("expected %d rows, got %d: %+v", len(want), len(rows), rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

// TestRowErrorsThousandsSeparator verifies that "1,234" decodes to 1234 on
// integer columns rather than poisoning the rest of the file.
func TestRowErrorsThousandsSeparator(t *testing.T) {
	in := "id,qty,price\nr1,5,10\nr2,\"1,234\",20\nr3,9,30\n"

	var rows []deliveryItem
	errs := 0
	err := UnmarshalStringWithRowErrors(in, func(re *RowError) error {
		errs++
		return nil
	}, &rows)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if errs != 0 {
		t.Fatalf("thousands separator must parse, got %d row errors", errs)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d: %+v", len(rows), rows)
	}
	if rows[1].QTY != 1234 {
		t.Fatalf("expected qty 1234, got %d", rows[1].QTY)
	}
}

// TestRowErrorsIsolatesBadRow verifies a single unparseable cell reports line,
// column, header and original value, skips only that row and leaves every other
// row intact and count-exact.
func TestRowErrorsIsolatesBadRow(t *testing.T) {
	in := strings.Join([]string{
		"id,qty,price",
		"r1,5,10",
		"r2,abc,20",
		"r3,9,30",
		"",
	}, "\n")

	var rows []deliveryItem
	var collected *RowError
	err := UnmarshalStringWithRowErrors(in, func(re *RowError) error {
		collected = re
		return nil
	}, &rows)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if collected == nil {
		t.Fatal("expected a RowError for the bad row")
	}
	if collected.Line != 3 {
		t.Fatalf("expected error on line 3, got %d", collected.Line)
	}
	if len(collected.Fields) != 1 {
		t.Fatalf("expected 1 field error, got %d", len(collected.Fields))
	}
	fe := collected.Fields[0]
	if fe.Column != 2 || fe.Header != "qty" || fe.Field != "qty" || fe.Value != "abc" {
		t.Fatalf("unexpected field error: %+v", fe)
	}
	if !errors.Is(fe, strconv.ErrSyntax) {
		t.Fatalf("expected strconv.ErrSyntax to wrap, got %v", fe.Err)
	}
	if !strings.Contains(fe.Error(), "abc") || !strings.Contains(fe.Error(), "qty") {
		t.Fatalf("error message must mention the original value and column: %v", fe)
	}

	want := []deliveryItem{
		{ID: "r1", QTY: 5, PRICE: 10},
		{ID: "r3", QTY: 9, PRICE: 30},
	}
	if len(rows) != len(want) {
		t.Fatalf("expected exactly %d valid rows, got %d: %+v", len(want), len(rows), rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

// TestRowErrorsMultipleBadCells verifies that every bad cell in a row is
// reported in one RowError.
func TestRowErrorsMultipleBadCells(t *testing.T) {
	in := "id,qty,price\nr1,bad,worse\n"

	var rows []deliveryItem
	var collected *RowError
	err := UnmarshalStringWithRowErrors(in, func(re *RowError) error {
		collected = re
		return nil
	}, &rows)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if collected == nil || len(collected.Fields) != 2 {
		t.Fatalf("expected 2 field errors, got %+v", collected)
	}
	if len(rows) != 0 {
		t.Fatalf("expected no valid rows, got %+v", rows)
	}
}

// TestRowErrorsHandlerAbort verifies a non-nil handler error stops decoding and
// is propagated to the caller.
func TestRowErrorsHandlerAbort(t *testing.T) {
	in := "id,qty,price\nr1,bad,10\nr2,2,20\n"
	stopErr := errors.New("stop now")

	var rows []deliveryItem
	err := UnmarshalStringWithRowErrors(in, func(re *RowError) error {
		return stopErr
	}, &rows)
	if !errors.Is(err, stopErr) {
		t.Fatalf("expected handler error to propagate, got %v", err)
	}
}

// TestRowErrorsStreaming verifies the channel path skips only invalid records
// while streaming every valid one.
func TestRowErrorsStreaming(t *testing.T) {
	in := "id,qty,price\nr1,1,10\nr2,bad,20\nr3,3,30\n"

	c := make(chan deliveryItem)
	errs := make(chan *RowError, 1)
	done := make(chan error, 1)
	go func() {
		done <- UnmarshalToChanWithRowErrors(strings.NewReader(in), func(re *RowError) error {
			errs <- re
			return nil
		}, c)
	}()

	var got []deliveryItem
	for v := range c {
		got = append(got, v)
	}
	if err := <-done; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	re := <-errs
	if re.Line != 3 || re.Fields[0].Column != 2 || re.Fields[0].Value != "bad" {
		t.Fatalf("unexpected row error: %+v", re)
	}
	want := []deliveryItem{
		{ID: "r1", QTY: 1, PRICE: 10},
		{ID: "r3", QTY: 3, PRICE: 30},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d streamed rows, got %d", len(want), len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestUnmarshallerRowErrors verifies the stateful Unmarshaller skips bad
// records transparently while returning every valid one.
func TestUnmarshallerRowErrors(t *testing.T) {
	in := "id,qty,price\nr1,1,10\nr2,bad,20\nr3,3,30\n"
	reader := csv.NewReader(strings.NewReader(in))
	var out deliveryItem

	var reported []*RowError
	um, err := NewUnmarshallerWithRowErrors(reader, &out, func(re *RowError) error {
		reported = append(reported, re)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var got []deliveryItem
	for {
		v, err := um.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected read error: %v", err)
		}
		got = append(got, *v.(*deliveryItem))
	}
	if len(reported) != 1 || reported[0].Line != 3 || reported[0].Fields[0].Value != "bad" {
		t.Fatalf("unexpected reported errors: %+v", reported)
	}
	if len(got) != 2 || got[0].ID != "r1" || got[1].ID != "r3" {
		t.Fatalf("unexpected rows: %+v", got)
	}
}

// TestRowErrorsEndToEndDeliveryList mirrors the supplier delivery list:
// uppercase headers, a thousands-separated quantity, a genuinely bad quantity
// in the middle of the file, and valid rows before and after it.
func TestRowErrorsEndToEndDeliveryList(t *testing.T) {
	in := strings.Join([]string{
		"ID,QTY,PRICE",
		"sku-001,12,100",
		"sku-002,\"1,234\",200",
		"sku-003,N/A,300",
		"sku-004,8,400",
		"sku-005,\"2,000\",500",
		"",
	}, "\n")

	var rows []deliveryItem
	var rowErrs []*RowError
	err := UnmarshalStringWithRowErrors(in, func(re *RowError) error {
		rowErrs = append(rowErrs, re)
		return nil
	}, &rows)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(rowErrs) != 1 {
		t.Fatalf("expected exactly 1 bad row, got %d: %+v", len(rowErrs), rowErrs)
	}
	re := rowErrs[0]
	if re.Line != 4 || len(re.Fields) != 1 {
		t.Fatalf("unexpected row error: %+v", re)
	}
	fe := re.Fields[0]
	if fe.Column != 2 || fe.Header != "QTY" || fe.Field != "qty" || fe.Value != "N/A" {
		t.Fatalf("unexpected field error detail: %+v", fe)
	}

	want := []deliveryItem{
		{ID: "sku-001", QTY: 12, PRICE: 100},
		{ID: "sku-002", QTY: 1234, PRICE: 200},
		{ID: "sku-004", QTY: 8, PRICE: 400},
		{ID: "sku-005", QTY: 2000, PRICE: 500},
	}
	if len(rows) != len(want) {
		t.Fatalf("expected %d valid rows, got %d: %+v", len(want), len(rows), rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

// TestRowErrorsLegacyBehaviorUnchanged ensures the plain Unmarshal path still
// aborts on the first bad cell with a *csv.ParseError carrying line and column.
func TestRowErrorsLegacyBehaviorUnchanged(t *testing.T) {
	in := "id,qty,price\nr1,1,10\nr2,bad,20\nr3,3,30\n"
	var rows []deliveryItem
	err := UnmarshalString(in, &rows)
	perr, ok := err.(*csv.ParseError)
	if !ok {
		t.Fatalf("expected *csv.ParseError, got %T: %v", err, err)
	}
	if perr.Line != 3 || perr.Column != 2 {
		t.Fatalf("expected line 3 column 2, got line %d column %d", perr.Line, perr.Column)
	}
	if !errors.Is(err, strconv.ErrSyntax) {
		t.Fatalf("expected strconv.ErrSyntax, got %v", err)
	}
}
