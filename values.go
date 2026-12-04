package sheets

import (
	"context"
	"errors"
	"fmt"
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
func (c *Client) First(ctx context.Context) ([]any, error) {
	values, err := c.All(ctx)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 || values[0] == nil {
		return []any{}, nil
	}

	return values[0], nil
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
// whose header, in the first row of the selected range, is its key. Keys
// that no header names are left out, and a header without a key or with a
// nil value gets "".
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

// text is a cell's value as text, "" for nil.
func text(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}

	return fmt.Sprint(value)
}
