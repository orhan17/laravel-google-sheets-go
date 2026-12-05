package sheets

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	sheetsapi "google.golang.org/api/sheets/v4"
)

// ErrNoHeader is the error of AppendRecords on a sheet without a header row.
var ErrNoHeader = errors.New("sheets: the sheet has no header row to match the records' keys to")

// All returns the values of the selected range, row by row. Empty cells at
// the end of a row, and empty rows at the end, are left out, as Google
// leaves them out.
func (c *Client) All(ctx context.Context) ([][]any, error) {
	made, id, a1, err := c.targetRange(ctx)
	if err != nil {
		return nil, err
	}

	call := made.sheets.Spreadsheets.Values.BatchGet(id).Ranges(a1).Context(ctx)
	if c.majorDimension != "" {
		call = call.MajorDimension(c.majorDimension)
	}
	if c.valueRenderOption != "" {
		call = call.ValueRenderOption(c.valueRenderOption)
	}
	if c.dateTimeRenderOption != "" {
		call = call.DateTimeRenderOption(c.dateTimeRenderOption)
	}

	res, err := call.Do()
	if err != nil {
		return nil, c.fail(ctx, "reading "+a1, err)
	}
	if len(res.ValueRanges) == 0 || res.ValueRanges[0] == nil || res.ValueRanges[0].Values == nil {
		return [][]any{}, nil
	}

	return res.ValueRanges[0].Values, nil
}

// First returns the first row of the selected range, such as the header.
// It reads only that row: the sheet's first row for a whole sheet, or A3:C3
// for A3:C. A range it can't narrow, such as a named range, one without a
// sheet, or one read by Columns, is read whole.
func (c *Client) First(ctx context.Context) ([]any, error) {
	read := c
	if a1, ok := c.firstRow(); ok {
		read = c.Range(a1)
	}
	values, err := read.All(ctx)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 || values[0] == nil {
		return []any{}, nil
	}

	return values[0], nil
}

// cellsPattern matches the cells of a plain A1 range: a cell, a range of
// cells, of columns or of rows, or a range from a cell to a column, such as
// "A3:C".
var cellsPattern = regexp.MustCompile(`^([A-Za-z]{1,3})?([0-9]+)?(?::([A-Za-z]{1,3})?([0-9]+)?)?$`)

// firstRow returns the range of the selected range's first row, and false
// when it can't tell which that is.
func (c *Client) firstRow() (string, bool) {
	if c == nil || (c.majorDimension != "" && c.majorDimension != Rows) {
		return "", false
	}
	if strings.TrimSpace(c.a1) == "" {
		if c.sheet == "" {
			return "", false
		}

		return quote(c.sheet) + "!1:1", true
	}

	// Without a sheet, the range may be a sheet's or a named range's name.
	a1 := c.Ranges()
	bang := strings.LastIndex(a1, "!")
	if bang < 0 {
		return "", false
	}
	sheet, cells := a1[:bang+1], strings.ReplaceAll(a1[bang+1:], "$", "")
	m := cellsPattern.FindStringSubmatch(cells)
	if m == nil {
		return "", false
	}
	column1, row1, column2, row2 := m[1], m[2], m[3], m[4]
	switch {
	case !strings.Contains(cells, ":"):
		// A cell is a row already.
		return "", false
	case column1 != "" && row1 != "" && column2 != "" && row2 != "":
		// A1:C9, and C9:A1, which Google reads as A1:C9.
		row := min(number(row1), number(row2))
		return fmt.Sprintf("%s%s%d:%s%d", sheet, column1, row, column2, row), true
	case column1 != "" && row1 != "" && column2 != "" && row2 == "":
		// A3:C, from row 3 down.
		return sheet + column1 + row1 + ":" + column2 + row1, true
	case column1 != "" && row1 == "" && column2 != "" && row2 == "":
		// A:C, whole columns.
		return sheet + column1 + "1:" + column2 + "1", true
	case column1 == "" && row1 != "" && column2 == "" && row2 != "":
		// 3:5, whole rows.
		row := min(number(row1), number(row2))
		return fmt.Sprintf("%s%d:%d", sheet, row, row), true
	}

	return "", false
}

// number parses a row number that cellsPattern matched.
func number(digits string) int {
	n, err := strconv.Atoi(digits)
	if err != nil {
		// Too many digits for an int: Google refuses such a range anyway.
		return math.MaxInt
	}

	return n
}

// Records returns the rows after the first, keyed by the first row's
// values, as Combine does.
func (c *Client) Records(ctx context.Context) (Records, error) {
	values, err := c.All(ctx)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return Records{}, nil
	}

	return Combine(values[0], values[1:]), nil
}

// Update writes values to the selected range, starting at its first cell. A
// nil cell keeps the cell's value, and "" empties it.
func (c *Client) Update(ctx context.Context, values [][]any) (*sheetsapi.BatchUpdateValuesResponse, error) {
	if err := c.check(); err != nil {
		return nil, err
	}

	return c.BatchUpdateValues(ctx, &sheetsapi.ValueRange{Range: c.a1, Values: values})
}

// BatchUpdateValues writes several ranges at once. A range without a sheet
// is in the selected sheet, as with Range.
func (c *Client) BatchUpdateValues(ctx context.Context, data ...*sheetsapi.ValueRange) (*sheetsapi.BatchUpdateValuesResponse, error) {
	made, id, err := c.target(ctx)
	if err != nil {
		return nil, err
	}

	ranges := make([]*sheetsapi.ValueRange, 0, len(data))
	for _, valueRange := range data {
		if valueRange == nil {
			continue
		}
		valueRange := *valueRange
		valueRange.Range = c.Range(valueRange.Range).Ranges()
		if valueRange.Range == "" {
			return nil, ErrNoRange
		}
		if valueRange.Values == nil {
			valueRange.Values = [][]any{}
		}
		ranges = append(ranges, &valueRange)
	}
	if len(ranges) == 0 {
		return nil, ErrNoRange
	}

	res, err := made.sheets.Spreadsheets.Values.BatchUpdate(id, &sheetsapi.BatchUpdateValuesRequest{
		ValueInputOption: orDefault(c.valueInputOption, Raw),
		Data:             ranges,
	}).Context(ctx).Do()
	if err != nil {
		return nil, c.fail(ctx, "updating "+describe(ranges), err)
	}

	return res, nil
}

func describe(ranges []*sheetsapi.ValueRange) string {
	names := make([]string, len(ranges))
	for i, valueRange := range ranges {
		names[i] = valueRange.Range
	}

	return strings.Join(names, ", ")
}

// Append adds values as rows after the table in the selected range.
func (c *Client) Append(ctx context.Context, values [][]any) (*sheetsapi.AppendValuesResponse, error) {
	made, id, a1, err := c.targetRange(ctx)
	if err != nil {
		return nil, err
	}
	if values == nil {
		values = [][]any{}
	}

	res, err := made.sheets.Spreadsheets.Values.Append(id, a1, &sheetsapi.ValueRange{Range: a1, Values: values}).
		ValueInputOption(orDefault(c.valueInputOption, Raw)).
		InsertDataOption(orDefault(c.insertDataOption, Overwrite)).
		Context(ctx).
		Do()
	if err != nil {
		return nil, c.fail(ctx, "appending to "+a1, err)
	}

	return res, nil
}

// AppendRecords appends records as rows, putting each value in the column
// whose header, in the first row of the selected range, is its key. It reads
// only the header row, as First does. Keys that no header names are left
// out, and a header without a key or with a nil value gets "".
func (c *Client) AppendRecords(ctx context.Context, records []map[string]any) (*sheetsapi.AppendValuesResponse, error) {
	header, err := c.First(ctx)
	if err != nil {
		return nil, err
	}
	if len(header) == 0 {
		return nil, ErrNoHeader
	}

	return c.Append(ctx, Order(header, records))
}

// Order returns records as rows in header's order, as AppendRecords appends
// them.
func Order(header []any, records []map[string]any) [][]any {
	rows := make([][]any, 0, len(records))
	for _, record := range records {
		row := make([]any, len(header))
		for i, name := range header {
			value, ok := record[text(name)]
			if !ok || value == nil {
				value = ""
			}
			row[i] = value
		}
		rows = append(rows, row)
	}

	return rows
}

// Clear empties the selected range, keeping its formatting.
func (c *Client) Clear(ctx context.Context) (*sheetsapi.ClearValuesResponse, error) {
	made, id, a1, err := c.targetRange(ctx)
	if err != nil {
		return nil, err
	}

	res, err := made.sheets.Spreadsheets.Values.Clear(id, a1, &sheetsapi.ClearValuesRequest{}).Context(ctx).Do()
	if err != nil {
		return nil, c.fail(ctx, "clearing "+a1, err)
	}

	return res, nil
}

// text is a cell's value as text, "" for nil. Numbers are written in full,
// never in exponent form, since UnformattedValue returns them as float64:
// 1234567 is "1234567", not "1.234567e+06".
func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	}

	return fmt.Sprint(value)
}
