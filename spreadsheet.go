package sheets

import (
	"context"
	"errors"
	"fmt"
	"strings"

	drive "google.golang.org/api/drive/v3"
	sheetsapi "google.golang.org/api/sheets/v4"
)

// spreadsheetType is the MIME type of Google Sheets files in Drive.
const spreadsheetType = "application/vnd.google-apps.spreadsheet"

// spreadsheetsQuery is the Drive query of the spreadsheets that aren't in
// the trash. Drive lists trashed files unless the query leaves them out.
const spreadsheetsQuery = "mimeType = '" + spreadsheetType + "' and trashed = false"

// SpreadsheetList returns the names of the spreadsheets the client may
// open, by ID, those in shared drives included. Spreadsheets in the trash
// are left out.
func (c *Client) SpreadsheetList(ctx context.Context) (map[string]string, error) {
	list := map[string]string{}
	err := c.files(ctx, spreadsheetsQuery, func(file *drive.File) bool {
		list[file.Id] = file.Name

		return true
	})
	if err != nil {
		return nil, err
	}

	return list, nil
}

// SpreadsheetByTitle selects the spreadsheet with title, found through
// Drive, in shared drives too. Spreadsheets in the trash are left out. When
// several have the title, it selects the first Drive lists.
func (c *Client) SpreadsheetByTitle(ctx context.Context, title string) (*Client, error) {
	var id string
	err := c.files(ctx, spreadsheetsQuery+" and name = '"+escapeQuery(title)+"'", func(file *drive.File) bool {
		id = file.Id

		return false
	})
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, fmt.Errorf("%w %q", ErrSpreadsheetNotFound, title)
	}

	return c.Spreadsheet(id), nil
}

// errStop ends a listing early.
type errStop struct{}

func (errStop) Error() string { return "stop" }

// files calls each with every Drive file that query finds, page by page,
// until each returns false.
func (c *Client) files(ctx context.Context, query string, each func(file *drive.File) bool) error {
	made, err := c.services(ctx)
	if err != nil {
		return err
	}

	call := made.drive.Files.List().Q(query).Fields("nextPageToken", "files(id, name)").
		SupportsAllDrives(true).IncludeItemsFromAllDrives(true)
	err = call.Pages(ctx, func(list *drive.FileList) error {
		for _, file := range list.Files {
			if file != nil && !each(file) {
				return errStop{}
			}
		}

		return nil
	})
	if err != nil && !errors.Is(err, errStop{}) {
		return c.fail(ctx, "listing spreadsheets", err)
	}

	return nil
}

// escapeQuery escapes a value for a single-quoted string in a Drive query.
func escapeQuery(value string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)
}

// SheetList returns the titles of the selected spreadsheet's sheets, by
// sheet ID.
func (c *Client) SheetList(ctx context.Context) (map[int64]string, error) {
	spreadsheet, err := c.spreadsheet(ctx)
	if err != nil {
		return nil, err
	}

	list := make(map[int64]string, len(spreadsheet.Sheets))
	for _, sheet := range spreadsheet.Sheets {
		if sheet != nil && sheet.Properties != nil {
			list[sheet.Properties.SheetId] = sheet.Properties.Title
		}
	}

	return list, nil
}

// SheetByID selects the sheet with id, the gid in the sheet's URL.
func (c *Client) SheetByID(ctx context.Context, id int64) (*Client, error) {
	list, err := c.SheetList(ctx)
	if err != nil {
		return nil, err
	}
	title, ok := list[id]
	if !ok {
		return nil, fmt.Errorf("%w with the ID %d", ErrSheetNotFound, id)
	}

	return c.Sheet(title), nil
}

// sheetID returns the ID of the sheet with title.
func (c *Client) sheetID(ctx context.Context, title string) (int64, error) {
	list, err := c.SheetList(ctx)
	if err != nil {
		return 0, err
	}
	for id, name := range list {
		if name == title {
			return id, nil
		}
	}

	return 0, fmt.Errorf("%w %q", ErrSheetNotFound, title)
}

// spreadsheet gets the selected spreadsheet, with only the sheets in ranges
// when there are some.
func (c *Client) spreadsheet(ctx context.Context, ranges ...string) (*sheetsapi.Spreadsheet, error) {
	made, id, err := c.target(ctx)
	if err != nil {
		return nil, err
	}

	spreadsheet, err := made.sheets.Spreadsheets.Get(id).Ranges(ranges...).Context(ctx).Do()
	if err != nil {
		return nil, c.fail(ctx, "getting the spreadsheet", err)
	}

	return spreadsheet, nil
}

// SpreadsheetProperties returns the selected spreadsheet's properties, such
// as its title and locale.
func (c *Client) SpreadsheetProperties(ctx context.Context) (*sheetsapi.SpreadsheetProperties, error) {
	spreadsheet, err := c.spreadsheet(ctx)
	if err != nil {
		return nil, err
	}
	if spreadsheet.Properties == nil {
		return &sheetsapi.SpreadsheetProperties{}, nil
	}

	return spreadsheet.Properties, nil
}

// SheetProperties returns the selected sheet's properties, such as its ID
// and grid size.
func (c *Client) SheetProperties(ctx context.Context) (*sheetsapi.SheetProperties, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	if c.sheet == "" {
		return nil, ErrNoRange
	}

	spreadsheet, err := c.spreadsheet(ctx, quote(c.sheet))
	if err != nil {
		return nil, err
	}
	if len(spreadsheet.Sheets) == 0 || spreadsheet.Sheets[0] == nil || spreadsheet.Sheets[0].Properties == nil {
		return nil, fmt.Errorf("%w %q", ErrSheetNotFound, c.sheet)
	}

	return spreadsheet.Sheets[0].Properties, nil
}

// AddSheet adds a sheet with title to the selected spreadsheet.
func (c *Client) AddSheet(ctx context.Context, title string) (*sheetsapi.BatchUpdateSpreadsheetResponse, error) {
	return c.BatchUpdate(ctx, &sheetsapi.Request{
		AddSheet: &sheetsapi.AddSheetRequest{Properties: &sheetsapi.SheetProperties{Title: title}},
	})
}

// DeleteSheet deletes the sheet with title from the selected spreadsheet.
func (c *Client) DeleteSheet(ctx context.Context, title string) (*sheetsapi.BatchUpdateSpreadsheetResponse, error) {
	id, err := c.sheetID(ctx, title)
	if err != nil {
		return nil, err
	}

	return c.BatchUpdate(ctx, &sheetsapi.Request{
		DeleteSheet: &sheetsapi.DeleteSheetRequest{SheetId: id},
	})
}

// RenameSheet gives the sheet with title the title newTitle.
func (c *Client) RenameSheet(ctx context.Context, title, newTitle string) (*sheetsapi.BatchUpdateSpreadsheetResponse, error) {
	id, err := c.sheetID(ctx, title)
	if err != nil {
		return nil, err
	}

	return c.BatchUpdate(ctx, &sheetsapi.Request{
		UpdateSheetProperties: &sheetsapi.UpdateSheetPropertiesRequest{
			Properties: &sheetsapi.SheetProperties{SheetId: id, Title: newTitle},
			Fields:     "title",
		},
	})
}

// BatchUpdate applies requests to the selected spreadsheet in one call, such
// as formatting, merging cells, or adding several sheets.
func (c *Client) BatchUpdate(ctx context.Context, requests ...*sheetsapi.Request) (*sheetsapi.BatchUpdateSpreadsheetResponse, error) {
	made, id, err := c.target(ctx)
	if err != nil {
		return nil, err
	}

	kept := make([]*sheetsapi.Request, 0, len(requests))
	for _, request := range requests {
		if request != nil {
			kept = append(kept, request)
		}
	}
	if len(kept) == 0 {
		return &sheetsapi.BatchUpdateSpreadsheetResponse{SpreadsheetId: id}, nil
	}

	res, err := made.sheets.Spreadsheets.BatchUpdate(id, &sheetsapi.BatchUpdateSpreadsheetRequest{Requests: kept}).Context(ctx).Do()
	if err != nil {
		return nil, c.fail(ctx, "updating the spreadsheet", err)
	}

	return res, nil
}
