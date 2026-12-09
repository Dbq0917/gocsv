package gocsv

import (
	"encoding/csv"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

type reconcileRow struct {
	ID     int    `csv:"id"`
	Name   string `csv:"name"`
	Amount int    `csv:"amount"`
}

func TestUnmarshalTolerantIsolatesBadRowsAndKeepsLineNumbers(t *testing.T) {
	const in = "id,name,amount\n" +
		"1,alice,100\n" +
		"2,bob,200,extra\n" + // line 3: too many columns
		"3,carol,300\n" +
		"4,dave\n" + // line 5: too few columns
		"5,erin,500\n" +
		"6,frank,not-a-number\n" + // line 7: type error
		"7,grace,700\n"

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantIDs := []int{1, 3, 5, 7}
	gotIDs := make([]int, len(rows))
	for i, row := range rows {
		gotIDs[i] = row.ID
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("good rows lost or reordered: got %v, want %v", gotIDs, wantIDs)
	}

	if report.Rows != 7 || report.GoodRows != 4 || report.BadRows != 3 {
		t.Fatalf("counts wrong: %+v", report)
	}

	wantLines := []int{3, 5, 7}
	gotLines := make([]int, len(report.RowErrors))
	for i, rowErr := range report.RowErrors {
		gotLines[i] = rowErr.Line
	}
	if !reflect.DeepEqual(gotLines, wantLines) {
		t.Fatalf("bad row line numbers wrong: got %v, want %v", gotLines, wantLines)
	}

	if !errors.Is(report.RowErrors[0], ErrRowFieldCount) || !errors.Is(report.RowErrors[1], ErrRowFieldCount) {
		t.Fatalf("width errors must wrap ErrRowFieldCount: %+v", report.RowErrors)
	}
	if errors.Is(report.RowErrors[2], ErrRowFieldCount) {
		t.Fatalf("type error must not be classified as a width error")
	}
	if report.RowErrors[2].Column != 3 {
		t.Fatalf("type error column = %d, want 3", report.RowErrors[2].Column)
	}
}

func TestUnmarshalTolerantRejectsWhenBadRatioReached(t *testing.T) {
	// 10 rows, 1 bad: accepted.
	oneBad := "id,name,amount\n" +
		"1,a,1\n2,b,2\n3,c,3\n4,d,4\n5,e,5\n" +
		"6,f,6\n7,g,7\n8,h,8\n9,i,9\nbad,row\n"

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(oneBad, &rows)
	if err != nil {
		t.Fatalf("10%% exactly should not reject, got: %v", err)
	}
	if report.BadRows != 1 || report.GoodRows != 9 || len(rows) != 9 {
		t.Fatalf("unexpected counts: %+v rows=%d", report, len(rows))
	}

	// Same 10 rows plus a good row and another bad one: 2/12 > 10% -> reject.
	twoBad := oneBad + "11,k,11\n12,row\n"
	rows = nil
	report, err = UnmarshalStringTolerant(twoBad, &rows)
	var ratioErr *BadRowRatioError
	if !errors.As(err, &ratioErr) {
		t.Fatalf("expected BadRowRatioError, got %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rejected file must not expose partial rows, got %d", len(rows))
	}
	if ratioErr.TotalRows != 12 || ratioErr.BadRows != 2 {
		t.Fatalf("ratio error counts wrong: %+v", ratioErr)
	}
	if report.BadRows != 2 || report.GoodRows != 10 {
		t.Fatalf("report must still describe every bad row: %+v", report)
	}

	// Zero threshold rejects on the first bad row.
	rows = nil
	_, err = UnmarshalStringTolerant(oneBad, &rows, WithMaxBadRowRatio(0))
	if !errors.As(err, &ratioErr) {
		t.Fatalf("zero threshold should reject on first bad row, got %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rejected file must not expose partial rows")
	}
}

func TestUnmarshalTolerantLineNumbersWithQuotedMultilineAndCRLF(t *testing.T) {
	const in = "id,name,amount\r\n" +
		"1,\"multi\r\nline\",100\r\n" + // physical lines 2-3
		"2,bob,200\r\n" + // line 4
		"3,carol,300,extra\r\n" + // line 5: bad width
		"4,dave,400\r\n" // line 6

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d good rows, want 3: %+v", len(rows), rows)
	}
	if rows[0].Name != "multi\nline" {
		t.Fatalf("quoted newline not decoded: %q", rows[0].Name)
	}
	if report.BadRows != 1 || report.RowErrors[0].Line != 5 {
		t.Fatalf("bad row must be reported on physical line 5: %+v", report.RowErrors)
	}

	// An unterminated quote consumes the rest of the stream and is fatal.
	const truncated = "id,name,amount\n1,a,1\n2,\"unterminated,2\n"
	rows = nil
	report, err = UnmarshalStringTolerant(truncated, &rows, WithMaxBadRowRatio(1))
	if err == nil {
		t.Fatalf("unterminated quote must surface an error")
	}
	if !errors.Is(err, csv.ErrQuote) {
		t.Fatalf("must wrap csv.ErrQuote, got %v", err)
	}
	if report != nil && report.GoodRows != 1 {
		t.Fatalf("good row before the malformed tail must be counted: %+v", report)
	}
	if len(rows) != 0 {
		t.Fatalf("fatal parse must not expose partial results, got %d rows", len(rows))
	}
}

func TestUnmarshalTolerantMalformedRowReportedWithLine(t *testing.T) {
	// Default reader resynchronizes after a bare quote error; the recovered
	// record is classified as malformed but the rest of the file survives.
	const in = "id,name,amount\n" +
		"1,a,1\n" +
		"2,bare\"quote,2\n" +
		"3,c,3\n"

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected fatal error: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d good rows, want 2", len(rows))
	}
	if report.BadRows != 1 {
		t.Fatalf("got %d bad rows, want 1", report.BadRows)
	}
	rowErr := report.RowErrors[0]
	if rowErr.Line != 3 || !errors.Is(rowErr, ErrMalformedRow) {
		t.Fatalf("malformed row misreported: %+v", rowErr)
	}
}

func TestUnmarshalTolerantLineNumbersAfterMultilineAndRecoveredError(t *testing.T) {
	// Physical layout:
	//   line 1: header
	//   lines 2-3: good row with a quoted two-line field
	//   line 4: good row
	//   line 5: recoverable bare-quote error (bad row)
	//   line 6: short row (bad width)
	//   line 7: good row
	const in = "id,name,amount\n" +
		"1,\"line1\nline2\",100\n" +
		"2,bob,200\n" +
		"3,ba\"re,300\n" +
		"4,short\n" +
		"5,grace,500\n"

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d good rows, want 3: %+v", len(rows), rows)
	}
	wantBadLines := []int{5, 6}
	gotBadLines := make([]int, len(report.RowErrors))
	for i, rowErr := range report.RowErrors {
		gotBadLines[i] = rowErr.Line
	}
	if !reflect.DeepEqual(gotBadLines, wantBadLines) {
		t.Fatalf("bad line numbers wrong: got %v, want %v", gotBadLines, wantBadLines)
	}
	if !errors.Is(report.RowErrors[0], ErrMalformedRow) || !errors.Is(report.RowErrors[1], ErrRowFieldCount) {
		t.Fatalf("bad row classification wrong: %+v", report.RowErrors)
	}
	if rows[0].ID != 1 || rows[1].ID != 2 || rows[2].ID != 5 {
		t.Fatalf("good rows misaligned: %+v", rows)
	}
}

func TestUnmarshalTolerantBadLastLineWithoutTrailingNewline(t *testing.T) {
	// The bad row is the last physical line and has no trailing newline:
	// it must still be isolated with the right line number.
	const in = "id,name,amount\n1,a,100\n2,b,200\nbad,row"

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 2 || rows[1].ID != 2 {
		t.Fatalf("good rows wrong: %+v", rows)
	}
	if report.Rows != 3 || report.BadRows != 1 {
		t.Fatalf("counts wrong: %+v", report)
	}
	if report.RowErrors[0].Line != 4 {
		t.Fatalf("last bad row line = %d, want 4", report.RowErrors[0].Line)
	}
}

func TestUnmarshalTolerantRowErrorMessageContainsLineAndColumn(t *testing.T) {
	const in = "id,name,amount\n1,a,1\n2,b,not-a-number\n"

	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	msg := report.RowErrors[0].Error()
	if !strings.Contains(msg, "line 3") || !strings.Contains(msg, "column 3") {
		t.Fatalf("error message must name line and column: %q", msg)
	}
}

func TestUnmarshalTolerantBadRowHandlerCanSuppress(t *testing.T) {
	const in = "id,name,amount\n1,a,1\nbad,row\n2,b,2\n"

	var rows []reconcileRow
	var seen []int
	report, err := UnmarshalStringTolerant(in, &rows, WithBadRowHandler(func(rowErr *RowError) bool {
		seen = append(seen, rowErr.Line)
		return true // suppress: not reported, not counted
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(seen, []int{3}) {
		t.Fatalf("handler line numbers wrong: %v", seen)
	}
	if report.BadRows != 0 || report.Rows != 3 || len(rows) != 2 {
		t.Fatalf("suppressed row must not count: %+v rows=%d", report, len(rows))
	}
}

func TestUnmarshalTolerantResetsReusedSlice(t *testing.T) {
	rows := []reconcileRow{{ID: 999}, {ID: 998}, {ID: 997}}
	report, err := UnmarshalStringTolerant("id,name,amount\n1,a,100\n2,b,200\n", &rows)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 2 {
		t.Fatalf("reused slice must be reset, got %+v", rows)
	}
	if report.GoodRows != 2 {
		t.Fatalf("counts wrong: %+v", report)
	}
}

func TestUnmarshalTolerantRejectsEmptyAndNonSlice(t *testing.T) {
	var rows []reconcileRow
	if _, err := UnmarshalStringTolerant("", &rows); !errors.Is(err, ErrEmptyCSVFile) {
		t.Fatalf("empty input: got %v, want ErrEmptyCSVFile", err)
	}

	var notASlice map[string]string
	if _, err := UnmarshalStringTolerant("id,name,amount\n1,a,1\n", &notASlice); err == nil {
		t.Fatal("non-slice output must be rejected")
	}
}

func TestUnmarshalTolerantWithCustomReader(t *testing.T) {
	originalReader := selfCSVReader
	defer SetCSVReader(originalReader)
	SetCSVReader(func(in io.Reader) CSVReader {
		r := csv.NewReader(in)
		r.Comma = ';'
		return r
	})

	const in = "id;name;amount\n1;a;100\n2;b;200;x\n3;c;300\n"
	var rows []reconcileRow
	report, err := UnmarshalStringTolerant(in, &rows, WithMaxBadRowRatio(1))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 3 {
		t.Fatalf("good rows wrong: %+v", rows)
	}
	if report.BadRows != 1 || report.RowErrors[0].Line != 3 {
		t.Fatalf("bad row report wrong: %+v", report.RowErrors)
	}
}

var benchmarkSink int

func BenchmarkUnmarshalTolerant100kWith10BadRows(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("id,name,amount\n")
	for i := 1; i <= 100000; i++ {
		if i%10000 == 0 {
			sb.WriteString("bad,row\n")
			continue
		}
		sb.WriteString("100000,client-name,4242\n")
	}
	input := sb.String()

	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		var rows []reconcileRow
		report, err := UnmarshalStringTolerant(input, &rows)
		if err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
		if report.GoodRows != 99990 || report.BadRows != 10 {
			b.Fatalf("counts wrong: %+v", report)
		}
		benchmarkSink = len(rows)
	}
}
