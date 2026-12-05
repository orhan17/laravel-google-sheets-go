package sheets

import (
	"context"
	"errors"
	"fmt"
	"strings"

	drive "google.golang.org/api/drive/v3"
	sheetsapi "google.golang.org/api/sheets/v4"
)

// Values of ValueInputOption.
const (
	// Raw stores values as they are. It is the default.
	Raw = "RAW"
	// UserEntered parses values as if a user typed them, so "=SUM(A1:A2)"
	// is a formula and "3" a number.
	UserEntered = "USER_ENTERED"
)

// Values of InsertDataOption.
const (
	// Overwrite writes appended rows over the empty cells after the table.
	// It is the default.
	Overwrite = "OVERWRITE"
	// InsertRows inserts new rows for appended values.
	InsertRows = "INSERT_ROWS"
)

// Values of MajorDimension.
const (
	Rows    = "ROWS"
	Columns = "COLUMNS"
)

// Values of ValueRenderOption.
const (
	FormattedValue   = "FORMATTED_VALUE"
	UnformattedValue = "UNFORMATTED_VALUE"
	Formula          = "FORMULA"
)

// Values of DateTimeRenderOption.
const (
	SerialNumber    = "SERIAL_NUMBER"
	FormattedString = "FORMATTED_STRING"
)

var (
	// ErrNoSpreadsheet is the error of a call that needs a spreadsheet
	// before one is selected.
	ErrNoSpreadsheet = errors.New("sheets: no spreadsheet is selected")
	// ErrNoRange is the error of a call that needs a sheet or a range
	// before one is selected.
	ErrNoRange = errors.New("sheets: no sheet or range is selected")
	// ErrSheetNotFound is the error of a sheet the spreadsheet doesn't have.
	ErrSheetNotFound = errors.New("sheets: the spreadsheet has no such sheet")
	// ErrSpreadsheetNotFound is the error of a title no spreadsheet has.
	ErrSpreadsheetNotFound = errors.New("sheets: no spreadsheet has the title")
	// ErrNotInstalled is the error of a zero Client.
	ErrNotInstalled = errors.New("sheets: the client wasn't made with Spreadsheet, WithToken or For")
)

// Client selects a spreadsheet, a sheet and a range, and reads and writes
// them. Its selection methods return a changed copy, so a client may be
// shared and chained from safely:
//
//	values, err := sheets.Spreadsheet(id).Sheet("Sheet 1").Range("A1:B2").All(r)
//
// The methods that call Google take the request's or job's context, which
// carries the application.
type Client struct {
	// installed is true for clients made by the package's functions.
	installed bool
	// user is set for clients that act as a user.
	user *user
	// err is a mistake found while the client was made, returned by every
	// call.
	err error

	spreadsheetID string
	sheet         string
	a1            string

	majorDimension       string
	valueRenderOption    string
	dateTimeRenderOption string
	valueInputOption     string
	insertDataOption     string
}

// Spreadsheet returns a client of the spreadsheet with the ID in its URL,
// docs.google.com/spreadsheets/d/{id}, that authenticates with the
// application's credentials.
func Spreadsheet(id string) *Client {
	return (&Client{installed: true}).Spreadsheet(id)
}

// SpreadsheetByTitle returns a client of the spreadsheet with title, found
// through Drive with the application's credentials.
func SpreadsheetByTitle(ctx context.Context, title string) (*Client, error) {
	return (&Client{installed: true}).SpreadsheetByTitle(ctx, title)
}

// SpreadsheetList returns the names of the spreadsheets the application's
// credentials may open, by ID.
func SpreadsheetList(ctx context.Context) (map[string]string, error) {
	return (&Client{installed: true}).SpreadsheetList(ctx)
}

func (c *Client) clone() *Client {
	if c == nil {
		return &Client{err: ErrNotInstalled}
	}
	clone := *c

	return &clone
}

// Spreadsheet selects the spreadsheet with id.
func (c *Client) Spreadsheet(id string) *Client {
	clone := c.clone()
	clone.spreadsheetID = id

	return clone
}

// Sheet selects the sheet with title. The title is taken as it is and
// quoted for A1 notation, so "'Notes" is the sheet whose title starts with
// an apostrophe, and "Other!A1" a sheet with that odd title, never a range:
// pass A1 text to Range instead.
func (c *Client) Sheet(title string) *Client {
	clone := c.clone()
	clone.sheet = title

	return clone
}

// Range selects a range in A1 notation, such as "A1:B2". A range without a
// sheet, such as "A1:B2", is in the selected sheet, and one with a sheet,
// such as "Sheet 2!A1", replaces it. An empty range selects the whole sheet.
func (c *Client) Range(a1 string) *Client {
	clone := c.clone()
	clone.a1 = a1

	return clone
}

// MajorDimension sets whether All reads Rows, the default, or Columns.
func (c *Client) MajorDimension(dimension string) *Client {
	clone := c.clone()
	clone.majorDimension = dimension

	return clone
}

// ValueRenderOption sets how All renders values: FormattedValue, the
// default, UnformattedValue or Formula.
func (c *Client) ValueRenderOption(option string) *Client {
	clone := c.clone()
	clone.valueRenderOption = option

	return clone
}

// DateTimeRenderOption sets how All renders dates when values are
// unformatted: SerialNumber, the default, or FormattedString.
func (c *Client) DateTimeRenderOption(option string) *Client {
	clone := c.clone()
	clone.dateTimeRenderOption = option

	return clone
}

// ValueInputOption sets how Update and Append store values: Raw, the
// default, or UserEntered.
func (c *Client) ValueInputOption(option string) *Client {
	clone := c.clone()
	clone.valueInputOption = option

	return clone
}

// InsertDataOption sets how Append adds rows: Overwrite, the default, or
// InsertRows.
func (c *Client) InsertDataOption(option string) *Client {
	clone := c.clone()
	clone.insertDataOption = option

	return clone
}

// When returns change(c) when condition is true, and c otherwise.
func (c *Client) When(condition bool, change func(c *Client) *Client) *Client {
	if condition && change != nil {
		return change(c.clone())
	}

	return c.clone()
}

// SpreadsheetID returns the selected spreadsheet's ID.
func (c *Client) SpreadsheetID() string {
	if c == nil {
		return ""
	}

	return c.spreadsheetID
}

// SheetTitle returns the selected sheet's title.
func (c *Client) SheetTitle() string {
	if c == nil {
		return ""
	}

	return c.sheet
}

// Ranges returns the A1 range that the client reads and writes: the range,
// prefixed with the sheet when it names none, or the whole sheet.
func (c *Client) Ranges() string {
	if c == nil {
		return ""
	}
	if strings.TrimSpace(c.a1) == "" {
		return quote(c.sheet)
	}
	if strings.Contains(c.a1, "!") || c.sheet == "" {
		return c.a1
	}

	return quote(c.sheet) + "!" + c.a1
}

// quote quotes a sheet's title for A1 notation, so titles with spaces, with
// quotes, or that look like cells, such as "A1", work. A title is always
// quoted, even one that starts with a quote, so it never carries A1 text of
// its own.
func quote(title string) string {
	if title == "" {
		return ""
	}

	return "'" + strings.ReplaceAll(title, "'", "''") + "'"
}

// String describes the client's selection. It never shows a token.
func (c *Client) String() string {
	if c == nil {
		return "sheets.Client(nil)"
	}

	return fmt.Sprintf("sheets.Client{spreadsheet: %q, range: %q, user: %t}", c.spreadsheetID, c.Ranges(), c.user != nil)
}

// Service returns the Sheets API service the client calls, for what the
// client doesn't cover.
func (c *Client) Service(ctx context.Context) (*sheetsapi.Service, error) {
	made, err := c.services(ctx)
	if err != nil {
		return nil, err
	}

	return made.sheets, nil
}

// DriveService returns the Drive API service the client lists spreadsheets
// with.
func (c *Client) DriveService(ctx context.Context) (*drive.Service, error) {
	made, err := c.services(ctx)
	if err != nil {
		return nil, err
	}

	return made.drive, nil
}

func (c *Client) check() error {
	if c == nil {
		return ErrNotInstalled
	}
	if c.err != nil {
		return c.err
	}
	if !c.installed && c.user == nil {
		return ErrNotInstalled
	}

	return nil
}

func (c *Client) services(ctx context.Context) (*services, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("sheets: the context is nil: pass the request's or job's context")
	}
	if c.user != nil {
		made, _, err := c.user.servicesFor(ctx)

		return made, err
	}

	return From(ctx).defaults()
}

// target returns the services and the selected spreadsheet, which the call
// needs.
func (c *Client) target(ctx context.Context) (*services, string, error) {
	made, err := c.services(ctx)
	if err != nil {
		return nil, "", err
	}
	if c.spreadsheetID == "" {
		return nil, "", ErrNoSpreadsheet
	}

	return made, c.spreadsheetID, nil
}

// targetRange is target for calls that need a range too.
func (c *Client) targetRange(ctx context.Context) (*services, string, string, error) {
	made, id, err := c.target(ctx)
	if err != nil {
		return nil, "", "", err
	}
	a1 := c.Ranges()
	if a1 == "" {
		return nil, "", "", ErrNoRange
	}

	return made, id, a1, nil
}

// fail describes err from the call named op, without the client's secrets.
func (c *Client) fail(ctx context.Context, op string, err error) error {
	err = fmt.Errorf("sheets: %s: %w", op, err)
	if c.user != nil {
		return redact(err, c.user.known()...)
	}

	return redact(err, string(From(ctx).Config().DeveloperKey))
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}
