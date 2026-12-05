package sheets_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/api/googleapi"
	sheetsapi "google.golang.org/api/sheets/v4"

	sheets "github.com/orhan17/laravel-google-sheets-go"
	"github.com/orhan17/laravel-google-sheets-go/sheetstest"
)

func equal(t testing.TB, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestAHandlerReadsRecordsKeyedByTheHeader(t *testing.T) {
	client, fake := fakeApp(t)

	client.Get("/customers").AssertOK().AssertExactJSON([]map[string]any{
		{"id": "1", "name": "name1", "mail": "mail1"},
		{"id": "2", "name": "name2", "mail": "mail2"},
	})

	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Path == "/v4/spreadsheets/"+book+"/values:batchGet" && req.Query.Get("ranges") == "'Customers'"
	})
}

func TestAHandlerAppendsARecordInTheHeadersOrder(t *testing.T) {
	client, fake := fakeApp(t)

	client.Post("/customers", url.Values{"customer": {`{"mail": "mail3", "id": 3, "name": "name3", "unknown": "x"}`}}).AssertOK()

	equal(t, fake.Values(book, "Customers"), [][]any{
		{"id", "name", "mail"},
		{"1", "name1", "mail1"},
		{"2", "name2", "mail2"},
		{3.0, "name3", "mail3"},
	})
}

func TestAFailureReachesTheHandler(t *testing.T) {
	client, fake := fakeApp(t)
	fake.Fail(403, "The caller does not have permission")

	client.Get("/customers").AssertInternalServerError()
}

func TestAllReadsTheSelectedRange(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()

	values, err := sheets.Spreadsheet(book).Sheet("Customers").Range("A1:B2").All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, values, [][]any{{"id", "name"}, {"1", "name1"}})

	values, err = sheets.Spreadsheet(book).Range("Customers!B2:C").All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, values, [][]any{{"name1", "mail1"}, {"name2", "mail2"}})

	first, err := sheets.Spreadsheet(book).Sheet("Customers").First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, first, []any{"id", "name", "mail"})
}

func TestAnEmptySheetReadsAsNoRows(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()
	orders := sheets.Spreadsheet(book).Sheet("Orders")

	values, err := orders.All(ctx)
	if err != nil || values == nil || len(values) != 0 {
		t.Errorf("All: got %#v, %v", values, err)
	}
	first, err := orders.First(ctx)
	if err != nil || first == nil || len(first) != 0 {
		t.Errorf("First: got %#v, %v", first, err)
	}
	records, err := orders.Records(ctx)
	if err != nil || records == nil || len(records) != 0 {
		t.Errorf("Records: got %#v, %v", records, err)
	}
}

func TestTheQueryOptionsAreSent(t *testing.T) {
	client, fake := fakeApp(t)

	values, err := sheets.Spreadsheet(book).Sheet("Customers").Range("A1:B2").
		MajorDimension(sheets.Columns).
		ValueRenderOption(sheets.UnformattedValue).
		DateTimeRenderOption(sheets.FormattedString).
		All(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	equal(t, values, [][]any{{"id", "1"}, {"name", "name1"}})

	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Query.Get("majorDimension") == "COLUMNS" &&
			req.Query.Get("valueRenderOption") == "UNFORMATTED_VALUE" &&
			req.Query.Get("dateTimeRenderOption") == "FORMATTED_STRING"
	})
}

func TestNoQueryOptionsAreSentUnlessSet(t *testing.T) {
	client, fake := fakeApp(t)

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
		t.Fatal(err)
	}

	fake.AssertNotSent(func(req sheetstest.Request) bool {
		return req.Query.Has("majorDimension") || req.Query.Has("valueRenderOption") || req.Query.Has("dateTimeRenderOption")
	})
}

func TestUpdateWritesFromTheRangesFirstCell(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	res, err := sheets.Spreadsheet(book).Sheet("Customers").Range("A4").Update(ctx, [][]any{{"3", "name3", "mail3"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalUpdatedCells != 3 || res.Responses[0].UpdatedRange != "Customers!A4:C4" {
		t.Errorf("got %+v", res.Responses[0])
	}

	equal(t, fake.Values(book, "Customers")[3], []any{"3", "name3", "mail3"})
	fake.AssertSent(func(req sheetstest.Request) bool {
		return strings.HasSuffix(req.Path, "values:batchUpdate") && strings.Contains(string(req.Body), `"valueInputOption":"RAW"`)
	})
}

func TestUserEnteredValuesAreParsed(t *testing.T) {
	client, fake := fakeApp(t)

	_, err := sheets.Spreadsheet(book).Sheet("Orders").ValueInputOption(sheets.UserEntered).Update(client.Context(), [][]any{{"42", "TRUE", "text"}})
	if err != nil {
		t.Fatal(err)
	}

	equal(t, fake.Values(book, "Orders"), [][]any{{42.0, true, "text"}})
}

func TestBatchUpdateValuesWritesSeveralRanges(t *testing.T) {
	client, fake := fakeApp(t)

	res, err := sheets.Spreadsheet(book).Sheet("Orders").BatchUpdateValues(client.Context(),
		&sheetsapi.ValueRange{Range: "A1", Values: [][]any{{"order"}}},
		nil,
		&sheetsapi.ValueRange{Range: "Customers!D1", Values: [][]any{{"phone"}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalUpdatedSheets != 2 {
		t.Errorf("got %d sheets", res.TotalUpdatedSheets)
	}

	equal(t, fake.Values(book, "Orders"), [][]any{{"order"}})
	equal(t, fake.Values(book, "Customers")[0], []any{"id", "name", "mail", "phone"})
}

func TestAppendAddsRowsAfterTheTable(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	res, err := sheets.Spreadsheet(book).Sheet("Customers").Append(ctx, [][]any{{"3", "name3", "mail3"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.TableRange != "Customers!A1:Z3" || res.Updates.UpdatedRange != "Customers!A4:C4" {
		t.Errorf("got table %q and updates %q", res.TableRange, res.Updates.UpdatedRange)
	}

	equal(t, len(fake.Values(book, "Customers")), 4)
	fake.AssertSent(func(req sheetstest.Request) bool {
		return strings.HasSuffix(req.Path, ":append") &&
			req.Query.Get("valueInputOption") == "RAW" &&
			req.Query.Get("insertDataOption") == "OVERWRITE"
	})
}

func TestAppendTakesItsOptions(t *testing.T) {
	client, fake := fakeApp(t)

	_, err := sheets.Spreadsheet(book).Sheet("Customers").
		ValueInputOption(sheets.UserEntered).
		InsertDataOption(sheets.InsertRows).
		Append(client.Context(), [][]any{{"3"}})
	if err != nil {
		t.Fatal(err)
	}

	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Query.Get("valueInputOption") == "USER_ENTERED" && req.Query.Get("insertDataOption") == "INSERT_ROWS"
	})
	equal(t, fake.Values(book, "Customers")[3], []any{3.0})
}

func TestAppendRecordsFillsMissingAndNilValues(t *testing.T) {
	client, fake := fakeApp(t)

	_, err := sheets.Spreadsheet(book).Sheet("Customers").AppendRecords(client.Context(), []map[string]any{
		{"name": "name3"},
		{"id": "4", "mail": nil},
		nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	values := fake.Values(book, "Customers")
	equal(t, values[3:], [][]any{{"", "name3"}, {"4"}})
}

func TestAppendRecordsNeedsAHeader(t *testing.T) {
	client, fake := fakeApp(t)

	_, err := sheets.Spreadsheet(book).Sheet("Orders").AppendRecords(client.Context(), []map[string]any{{"id": 1}})
	if !errors.Is(err, sheets.ErrNoHeader) {
		t.Errorf("got %v", err)
	}
	fake.AssertNotSent(func(req sheetstest.Request) bool { return strings.HasSuffix(req.Path, ":append") })
}

func TestClearEmptiesTheRange(t *testing.T) {
	client, fake := fakeApp(t)

	res, err := sheets.Spreadsheet(book).Sheet("Customers").Range("A2:C2").Clear(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedRange != "Customers!A2:C2" {
		t.Errorf("got %q", res.ClearedRange)
	}

	equal(t, fake.Values(book, "Customers"), [][]any{{"id", "name", "mail"}, {}, {"2", "name2", "mail2"}})
}

func TestSheetTitlesWithQuotesWork(t *testing.T) {
	client, fake := fakeApp(t)
	fake.AddSpreadsheet("odd", "Odd", sheetstest.Sheet{Title: "Bob's A1", Values: [][]any{{"x", "y"}}})

	values, err := sheets.Spreadsheet("odd").Sheet("Bob's A1").Range("B1").All(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	equal(t, values, [][]any{{"y"}})
}

func TestSheetListAndSheetByID(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()

	list, err := sheets.Spreadsheet(book).SheetList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, list, map[int64]string{0: "Customers", 1: "Orders"})

	orders, err := sheets.Spreadsheet(book).SheetByID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if orders.SheetTitle() != "Orders" || orders.SpreadsheetID() != book {
		t.Errorf("got %s", orders)
	}

	if _, err := sheets.Spreadsheet(book).SheetByID(ctx, 9); !errors.Is(err, sheets.ErrSheetNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestAddRenameAndDeleteSheets(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()
	spreadsheet := sheets.Spreadsheet(book)

	res, err := spreadsheet.AddSheet(ctx, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if res.Replies[0].AddSheet.Properties.Title != "Archive" {
		t.Errorf("got %+v", res.Replies[0])
	}

	if _, err := spreadsheet.RenameSheet(ctx, "Archive", "Old"); err != nil {
		t.Fatal(err)
	}
	equal(t, fake.SheetTitles(book), []string{"Customers", "Orders", "Old"})

	if _, err := spreadsheet.DeleteSheet(ctx, "Customers"); err != nil {
		t.Fatal(err)
	}
	equal(t, fake.SheetTitles(book), []string{"Orders", "Old"})

	if _, err := spreadsheet.DeleteSheet(ctx, "Missing"); !errors.Is(err, sheets.ErrSheetNotFound) {
		t.Errorf("got %v", err)
	}
	if _, err := spreadsheet.RenameSheet(ctx, "Missing", "x"); !errors.Is(err, sheets.ErrSheetNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestAddingASheetTwiceIsGooglesError(t *testing.T) {
	client, _ := fakeApp(t)

	_, err := sheets.Spreadsheet(book).AddSheet(client.Context(), "Orders")
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("got %v", err)
	}
}

func TestBatchUpdateSendsEveryRequest(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	res, err := sheets.Spreadsheet(book).BatchUpdate(ctx,
		&sheetsapi.Request{AddSheet: &sheetsapi.AddSheetRequest{Properties: &sheetsapi.SheetProperties{Title: "A"}}},
		nil,
		&sheetsapi.Request{AddSheet: &sheetsapi.AddSheetRequest{Properties: &sheetsapi.SheetProperties{Title: "B"}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, len(res.Replies), 2)
	equal(t, fake.SheetTitles(book), []string{"Customers", "Orders", "A", "B"})

	before := len(fake.Requests())
	res, err = sheets.Spreadsheet(book).BatchUpdate(ctx)
	if err != nil || res.SpreadsheetId != book {
		t.Errorf("got %+v, %v", res, err)
	}
	if len(fake.Requests()) != before {
		t.Error("an empty batch was sent")
	}
}

func TestProperties(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()

	spreadsheet, err := sheets.Spreadsheet(book).SpreadsheetProperties(ctx)
	if err != nil || spreadsheet.Title != "Shop" {
		t.Errorf("got %+v, %v", spreadsheet, err)
	}

	sheet, err := sheets.Spreadsheet(book).Sheet("Orders").SheetProperties(ctx)
	if err != nil || sheet.Title != "Orders" || sheet.SheetId != 1 || sheet.GridProperties.RowCount != 1000 {
		t.Errorf("got %+v, %v", sheet, err)
	}

	if _, err := sheets.Spreadsheet(book).SheetProperties(ctx); !errors.Is(err, sheets.ErrNoRange) {
		t.Errorf("without a sheet: got %v", err)
	}
	if _, err := sheets.Spreadsheet(book).Sheet("Missing").SheetProperties(ctx); err == nil {
		t.Error("a missing sheet has properties")
	}
}

func TestSpreadsheetListFollowsEveryPage(t *testing.T) {
	client, fake := fakeApp(t)
	fake.PageSize(1).
		AddSpreadsheet("second", "Second").
		AddFile(sheetstest.File{ID: "doc", Name: "Notes", MimeType: "application/vnd.google-apps.document"})

	list, err := sheets.SpreadsheetList(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	equal(t, list, map[string]string{book: "Shop", "second": "Second"})
}

func TestSpreadsheetByTitleSelectsIt(t *testing.T) {
	client, fake := fakeApp(t)
	fake.AddSpreadsheet("quoted", `Bob's \ book`, sheetstest.Sheet{Title: "Sheet1", Values: [][]any{{"hi"}}})
	ctx := client.Context()

	spreadsheet, err := sheets.SpreadsheetByTitle(ctx, `Bob's \ book`)
	if err != nil {
		t.Fatal(err)
	}
	values, err := spreadsheet.Sheet("Sheet1").All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, values, [][]any{{"hi"}})

	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Query.Get("q") == `mimeType = 'application/vnd.google-apps.spreadsheet' and trashed = false and name = 'Bob\'s \\ book'`
	})

	if _, err := sheets.SpreadsheetByTitle(ctx, "Nothing"); !errors.Is(err, sheets.ErrSpreadsheetNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestSpreadsheetByTitleStopsAtTheFirstMatch(t *testing.T) {
	client, fake := fakeApp(t)
	fake.PageSize(1).AddSpreadsheet("twin-1", "Twin").AddSpreadsheet("twin-2", "Twin")

	spreadsheet, err := sheets.SpreadsheetByTitle(client.Context(), "Twin")
	if err != nil || spreadsheet.SpreadsheetID() != "twin-1" {
		t.Fatalf("got %v, %v", spreadsheet, err)
	}

	pages := 0
	for _, req := range fake.Requests() {
		if req.Path == "/drive/v3/files" {
			pages++
		}
	}
	equal(t, pages, 1)
}

func TestDriveFailuresAreReturned(t *testing.T) {
	client, fake := fakeApp(t)
	fake.Fail(403, "Drive is off")

	if _, err := sheets.SpreadsheetList(client.Context()); err == nil || !strings.Contains(err.Error(), "Drive is off") {
		t.Errorf("got %v", err)
	}
}

func TestCallsNeedASelection(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	nothing := sheets.Spreadsheet("")
	for name, err := range map[string]error{
		"All":         second(nothing.Sheet("Customers").All(ctx)),
		"Update":      second(nothing.Sheet("Customers").Update(ctx, nil)),
		"SheetList":   second(nothing.SheetList(ctx)),
		"BatchUpdate": second(nothing.BatchUpdate(ctx)),
	} {
		if !errors.Is(err, sheets.ErrNoSpreadsheet) {
			t.Errorf("%s: got %v", name, err)
		}
	}

	noRange := sheets.Spreadsheet(book)
	for name, err := range map[string]error{
		"All":               second(noRange.All(ctx)),
		"Update":            second(noRange.Update(ctx, [][]any{{"x"}})),
		"Append":            second(noRange.Append(ctx, nil)),
		"Clear":             second(noRange.Clear(ctx)),
		"BatchUpdateValues": second(noRange.BatchUpdateValues(ctx)),
	} {
		if !errors.Is(err, sheets.ErrNoRange) {
			t.Errorf("%s: got %v", name, err)
		}
	}

	if len(fake.Requests()) != 0 {
		t.Errorf("sent %d requests", len(fake.Requests()))
	}
}

func second[T any](_ T, err error) error { return err }

func TestNilValuesDontPanic(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()
	customers := sheets.Spreadsheet(book).Sheet("Customers")

	if _, err := customers.Range("D1").Update(ctx, nil); err != nil {
		t.Errorf("Update: %v", err)
	}
	if _, err := customers.Append(ctx, nil); err != nil {
		t.Errorf("Append: %v", err)
	}
	if _, err := customers.AppendRecords(ctx, nil); err != nil {
		t.Errorf("AppendRecords: %v", err)
	}
}

func TestAZeroClientReturnsAnError(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()

	var nilClient *sheets.Client
	for name, c := range map[string]*sheets.Client{"nil": nilClient, "zero": {}, "chained": nilClient.Spreadsheet(book).Sheet("Customers")} {
		if _, err := c.All(ctx); !errors.Is(err, sheets.ErrNotInstalled) {
			t.Errorf("%s All: got %v", name, err)
		}
		if _, err := c.Update(ctx, nil); !errors.Is(err, sheets.ErrNotInstalled) {
			t.Errorf("%s Update: got %v", name, err)
		}
		if _, err := c.SheetProperties(ctx); !errors.Is(err, sheets.ErrNotInstalled) {
			t.Errorf("%s SheetProperties: got %v", name, err)
		}
		if _, err := c.Service(ctx); !errors.Is(err, sheets.ErrNotInstalled) {
			t.Errorf("%s Service: got %v", name, err)
		}
		if _, err := c.DriveService(ctx); !errors.Is(err, sheets.ErrNotInstalled) {
			t.Errorf("%s DriveService: got %v", name, err)
		}
		if _, err := c.Token(ctx); !errors.Is(err, sheets.ErrNotInstalled) {
			t.Errorf("%s Token: got %v", name, err)
		}
	}
	equal(t, nilClient.Ranges(), "")
	equal(t, nilClient.SpreadsheetID(), "")
	equal(t, nilClient.SheetTitle(), "")
	equal(t, nilClient.String(), "sheets.Client(nil)")
}

func TestANilContextReturnsAnError(t *testing.T) {
	var ctx context.Context
	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(ctx); err == nil || !strings.Contains(err.Error(), "context is nil") {
		t.Errorf("got %v", err)
	}
}

func TestTheServicesAreMadeOnce(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()

	first, err := sheets.Spreadsheet(book).Service(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := sheets.Spreadsheet("other").Service(ctx)
	if first != again {
		t.Error("the Sheets service was made twice")
	}
	drive, err := sheets.Spreadsheet(book).DriveService(ctx)
	if err != nil || drive == nil {
		t.Errorf("got %v, %v", drive, err)
	}
}

func TestTheServiceCoversWhatTheClientDoesnt(t *testing.T) {
	client, _ := fakeApp(t)
	ctx := client.Context()

	service, err := sheets.Spreadsheet(book).Service(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := service.Spreadsheets.Values.BatchGet(book).Ranges("Customers!A1").Context(ctx).Do()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, res.ValueRanges[0].Values, [][]any{{"id"}})
}

func TestWhenAppliesTheChangeOnlyWhenTrue(t *testing.T) {
	base := sheets.Spreadsheet(book).Sheet("Customers")
	ranged := func(c *sheets.Client) *sheets.Client { return c.Range("A1") }

	equal(t, base.When(true, ranged).Ranges(), "'Customers'!A1")
	equal(t, base.When(false, ranged).Ranges(), "'Customers'")
	equal(t, base.When(true, nil).Ranges(), "'Customers'")
	if base.When(false, ranged) == base {
		t.Error("When returned the client itself")
	}
}

func TestSelectionsDontChangeTheClientTheyComeFrom(t *testing.T) {
	base := sheets.Spreadsheet(book)
	customers := base.Sheet("Customers")
	_ = customers.Range("A1")

	equal(t, base.Ranges(), "")
	equal(t, customers.Ranges(), "'Customers'")
}

func TestRegisteringTwiceStartsFresh(t *testing.T) {
	pkg := sheets.New(func(cfg *sheets.Config) { cfg.Scopes = append(cfg.Scopes, "extra") })
	newApp(t, pkg)
	client := newApp(t, pkg)

	equal(t, sheets.From(client.Context()).Config().Scopes, append(slices.Clone(sheets.DefaultScopes), "extra"))
}

func TestFailedCallsNameWhatTheyDid(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()
	customers := sheets.Spreadsheet(book).Sheet("Customers")

	for want, call := range map[string]func() error{
		"reading 'Customers'": func() error { return second(customers.All(ctx)) },
		"updating 'Customers'!A4, Orders!A1": func() error {
			return second(customers.BatchUpdateValues(ctx, &sheetsapi.ValueRange{Range: "A4"}, &sheetsapi.ValueRange{Range: "Orders!A1"}))
		},
		"appending to 'Customers'": func() error { return second(customers.Append(ctx, [][]any{{"x"}})) },
		"clearing 'Customers'!A1":  func() error { return second(customers.Range("A1").Clear(ctx)) },
		"getting the spreadsheet":  func() error { return second(customers.SpreadsheetProperties(ctx)) },
		"updating the spreadsheet": func() error { return second(customers.AddSheet(ctx, "New")) },
		"listing spreadsheets":     func() error { return second(customers.SpreadsheetByTitle(ctx, "Shop")) },
	} {
		fake.Fail(403, "The caller does not have permission")
		err := call()
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != 403 || !strings.HasPrefix(err.Error(), "sheets: "+want+": ") {
			t.Errorf("%s: got %v", want, err)
		}
	}

	for name, call := range map[string]func() error{
		"First":         func() error { return second(customers.First(ctx)) },
		"Records":       func() error { return second(customers.Records(ctx)) },
		"AppendRecords": func() error { return second(customers.AppendRecords(ctx, nil)) },
		"SheetByID":     func() error { return second(customers.SheetByID(ctx, 0)) },
		"DeleteSheet":   func() error { return second(customers.DeleteSheet(ctx, "Orders")) },
		"RenameSheet":   func() error { return second(customers.RenameSheet(ctx, "Orders", "x")) },
		"SheetProperties": func() error {
			return second(customers.SheetProperties(ctx))
		},
	} {
		fake.Fail(404, "Requested entity was not found.")
		if err := call(); err == nil {
			t.Errorf("%s: the failure was lost", name)
		}
	}
	equal(t, fake.SheetTitles(book), []string{"Customers", "Orders"})
}

func TestBatchUpdateValuesNeedsARangeForEachWrite(t *testing.T) {
	client, _ := fakeApp(t)

	_, err := sheets.Spreadsheet(book).BatchUpdateValues(client.Context(), &sheetsapi.ValueRange{Values: [][]any{{"x"}}})
	if !errors.Is(err, sheets.ErrNoRange) {
		t.Errorf("got %v", err)
	}
}
