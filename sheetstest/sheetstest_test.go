package sheetstest

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func equal(t testing.TB, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

// call sends a request to f and decodes its JSON answer.
func call(t *testing.T, f *Fake, method, path string, body string) (int, map[string]any) {
	t.Helper()

	req, err := http.NewRequest(method, f.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)

	var answer map[string]any
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}

	return res.StatusCode, answer
}

func message(answer map[string]any) string {
	e, _ := answer["error"].(map[string]any)
	m, _ := e["message"].(string)

	return m
}

func TestCellsParse(t *testing.T) {
	for cells, want := range map[string]area{
		"":       {r2: -1, c2: -1},
		"A1":     {},
		"b3":     {r1: 2, c1: 1, r2: 2, c2: 1},
		"A1:C2":  {r2: 1, c2: 2},
		"A:B":    {r2: -1, c2: 1},
		"2:3":    {r1: 1, r2: 2, c2: -1},
		"A2:B":   {r1: 1, r2: -1, c2: 1},
		"AA10":   {r1: 9, c1: 26, r2: 9, c2: 26},
		"$A$1":   {},
		"ZZ1:A1": {c1: 701, c2: 0},
	} {
		got, ok := cellsOf(cells)
		if !ok || got != want {
			t.Errorf("%q: got %+v, %t, want %+v", cells, got, ok, want)
		}
	}

	for _, cells := range []string{"A1:B2:C3", "A0", "1A", "Ä1", ":", "A1:"} {
		if _, ok := cellsOf(cells); ok {
			t.Errorf("%q parsed", cells)
		}
	}
}

func TestColumnNames(t *testing.T) {
	for column, want := range map[int]string{0: "A", 25: "Z", 26: "AA", 701: "ZZ", 702: "AAA"} {
		if got := columnName(column); got != want {
			t.Errorf("%d: got %q, want %q", column, got, want)
		}
	}
}

func TestRangesFindTheirSheet(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S", Sheet{Title: "First"}, Sheet{Title: "It's"}, Sheet{Title: "A1"})
	s := f.find("s")

	for a1, want := range map[string]string{
		"First":       "First",
		"B2":          "First",
		"'It''s'!A1":  "It's",
		"'It''s'":     "It's",
		"A1":          "A1",
		"First!A1:B2": "First",
	} {
		sh, _, err := s.parse(a1)
		if err != nil || sh.title != want {
			t.Errorf("%q: got %v, %v", a1, sh, err)
		}
	}

	for _, a1 := range []string{"Missing!A1", "'Unclosed", "'First'A1", "First!A1:B2:C3"} {
		if _, _, err := s.parse(a1); err == nil || err.status != 400 {
			t.Errorf("%q parsed", a1)
		}
	}
}

func TestReadingTrimsAndRenders(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S", Sheet{Title: "Data", Values: [][]any{
		{"a", 1.5, true, ""},
		{},
		{nil, "x", nil},
		{"", nil},
	}})

	query := url.Values{"ranges": {"Data"}}
	status, answer := call(t, f, "GET", "/v4/spreadsheets/s/values:batchGet?"+query.Encode(), "")
	equal(t, status, 200)
	ranges := answer["valueRanges"].([]any)[0].(map[string]any)
	equal(t, ranges["values"], []any{[]any{"a", "1.5", "TRUE"}, []any{}, []any{"", "x"}})
	equal(t, ranges["range"], "Data!A1:Z1000")

	query.Set("valueRenderOption", "UNFORMATTED_VALUE")
	query.Set("majorDimension", "COLUMNS")
	_, answer = call(t, f, "GET", "/v4/spreadsheets/s/values:batchGet?"+query.Encode(), "")
	ranges = answer["valueRanges"].([]any)[0].(map[string]any)
	equal(t, ranges["values"], []any{[]any{"a"}, []any{1.5, "", "x"}, []any{true}})
	equal(t, ranges["majorDimension"], "COLUMNS")

	query.Set("ranges", "Data!D1:E9")
	_, answer = call(t, f, "GET", "/v4/spreadsheets/s/values:batchGet?"+query.Encode(), "")
	if _, ok := answer["valueRanges"].([]any)[0].(map[string]any)["values"]; ok {
		t.Error("an empty range has values")
	}
}

func TestAppendingInsertsRows(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S", Sheet{Title: "Data", Values: [][]any{
		{"h"}, {"1"}, {}, {}, {"below"},
	}})

	status, answer := call(t, f, "POST", "/v4/spreadsheets/s/values/Data!A1:A2:append?valueInputOption=RAW&insertDataOption=INSERT_ROWS", `{"values": [["2"]]}`)
	equal(t, status, 200)
	equal(t, answer["tableRange"], "Data!A1:Z2")
	equal(t, answer["updates"].(map[string]any)["updatedRange"], "Data!A3")
	equal(t, f.Values("s", "Data"), [][]any{{"h"}, {"1"}, {"2"}, {}, {}, {"below"}})

	f.AddSpreadsheet("t", "T", Sheet{Title: "Data", Values: [][]any{{"h"}, {"1"}, {}, {"below"}}})
	call(t, f, "POST", "/v4/spreadsheets/t/values/Data!A1:append?valueInputOption=RAW&insertDataOption=INSERT_ROWS", `{"values": [["2"], ["3"]]}`)
	equal(t, f.Values("t", "Data"), [][]any{{"h"}, {"1"}, {"2"}, {"3"}, {}, {"below"}})

	f.AddSpreadsheet("o", "O", Sheet{Title: "Data", Values: [][]any{{}, {"h"}, {}, {"below"}}})
	_, answer = call(t, f, "POST", "/v4/spreadsheets/o/values/Data:append?valueInputOption=RAW", `{"values": [["2"]]}`)
	equal(t, answer["tableRange"], "Data!A2:Z2")
	equal(t, f.Values("o", "Data"), [][]any{{}, {"h"}, {"2"}, {"below"}})

	f.AddSpreadsheet("u", "U", Sheet{Title: "Data", Values: [][]any{{"h"}}})
	_, answer = call(t, f, "POST", "/v4/spreadsheets/u/values/Data!C5:append?valueInputOption=RAW", `{"values": [["x"]]}`)
	if _, ok := answer["tableRange"]; ok {
		t.Error("an empty range has a table")
	}
	equal(t, f.Values("u", "Data"), [][]any{{"h"}, {}, {}, {}, {"", "", "x"}})
}

func TestClearingAnOpenRange(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S", Sheet{Title: "Data", Values: [][]any{{"a", "b"}, {"c", "d"}}})

	status, answer := call(t, f, "POST", "/v4/spreadsheets/s/values/Data!B:B:clear", `{}`)
	equal(t, status, 200)
	equal(t, answer["clearedRange"], "Data!B1:B1000")
	equal(t, f.Values("s", "Data"), [][]any{{"a"}, {"c"}})
}

func TestBatchUpdatesApplyAllOrNothing(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S", Sheet{Title: "One"}, Sheet{Title: "Two"})

	status, answer := call(t, f, "POST", "/v4/spreadsheets/s:batchUpdate", `{"requests": [
		{"addSheet": {"properties": {"title": "Three"}}},
		{"updateSheetProperties": {"properties": {"sheetId": 0, "title": "Renamed"}, "fields": "title"}},
		{"deleteSheet": {"sheetId": 1}},
		{"deleteSheet": {"sheetId": 7}}
	]}`)
	equal(t, status, 400)
	equal(t, message(answer), "Invalid requests[3]: No grid with id: 7")
	equal(t, f.SheetTitles("s"), []string{"One", "Two"})

	status, answer = call(t, f, "POST", "/v4/spreadsheets/s:batchUpdate", `{"requests": [
		{"addSheet": {"properties": {}}},
		{"updateSheetProperties": {"properties": {"sheetId": 1, "title": "Ignored"}, "fields": "gridProperties"}},
		{"repeatCell": {}}
	]}`)
	equal(t, status, 200)
	equal(t, len(answer["replies"].([]any)), 3)
	equal(t, f.SheetTitles("s"), []string{"One", "Two", "Sheet3"})

	for body, want := range map[string]string{
		`{"requests": [{"updateSheetProperties": {"properties": {"sheetId": 0, "title": "Two"}, "fields": "title"}}]}`: "already exists",
		`{"requests": [{"updateSheetProperties": {"properties": {"sheetId": 9, "title": "X"}, "fields": "title"}}]}`:   "No grid with id: 9",
		`not json`: "Invalid JSON",
	} {
		if status, answer := call(t, f, "POST", "/v4/spreadsheets/s:batchUpdate", body); status != 400 || !strings.Contains(message(answer), want) {
			t.Errorf("%s: got %d %s", body, status, message(answer))
		}
	}

	f.AddSpreadsheet("one", "One", Sheet{Title: "Only"})
	if status, answer := call(t, f, "POST", "/v4/spreadsheets/one:batchUpdate", `{"requests": [{"deleteSheet": {"sheetId": 0}}]}`); status != 400 || !strings.Contains(message(answer), "all the sheets") {
		t.Errorf("got %d %s", status, message(answer))
	}
}

func TestErrorsAreShapedAsGooglesAre(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S")

	for _, test := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"GET", "/v4/spreadsheets/missing", "", 404, "Requested entity was not found."},
		{"GET", "/v4/spreadsheets/s?ranges=Nope!A1", "", 400, "Unable to parse range: Nope!A1"},
		{"GET", "/elsewhere", "", 404, "The fake has no GET /elsewhere."},
		{"POST", "/v4/spreadsheets/s/values/Sheet1:nothing", "{}", 404, "The fake has no"},
		{"POST", "/v4/spreadsheets/s/values/Sheet1", "{}", 404, "The fake has no"},
		{"POST", "/v4/spreadsheets/s/values:batchUpdate", `{"data": []}`, 400, "'valueInputOption' is required"},
		{"POST", "/v4/spreadsheets/s/values:batchUpdate", `[`, 400, "Invalid JSON"},
		{"POST", "/v4/spreadsheets/s/values/Sheet1:append", `{}`, 400, "'valueInputOption' is required"},
		{"POST", "/v4/spreadsheets/s/values/Sheet1:append?valueInputOption=RAW", `[`, 400, "Invalid JSON"},
		{"GET", "/drive/v3/files?q=" + url.QueryEscape("starred = true"), "", 400, "Invalid Value"},
		{"GET", "/drive/v3/files?q=" + url.QueryEscape("name contains 'x'"), "", 400, "Invalid Value"},
	} {
		status, answer := call(t, f, test.method, test.path, test.body)
		if status != test.status || !strings.Contains(message(answer), test.want) {
			t.Errorf("%s %s: got %d %q", test.method, test.path, status, message(answer))
		}
		if code := answer["error"].(map[string]any)["code"]; code != float64(test.status) {
			t.Errorf("%s %s: the code is %v", test.method, test.path, code)
		}
	}

	f.Fail(429, "slow down").Fail(418, "teapot")
	_, answer := call(t, f, "GET", "/v4/spreadsheets/s", "")
	equal(t, answer["error"].(map[string]any)["status"], "RESOURCE_EXHAUSTED")
	_, answer = call(t, f, "GET", "/v4/spreadsheets/s", "")
	equal(t, answer["error"].(map[string]any)["status"], "UNKNOWN")
	if status, _ := call(t, f, "GET", "/v4/spreadsheets/s", ""); status != 200 {
		t.Error("a failure was used twice")
	}
}

func TestDriveQueries(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s1", "Budget").AddSpreadsheet("s2", "Plan").
		AddFile(File{ID: "d", Name: "Budget", MimeType: "application/vnd.google-apps.document"})

	list := func(q string, extra string) []any {
		_, answer := call(t, f, "GET", "/drive/v3/files?q="+url.QueryEscape(q)+extra, "")
		files := answer["files"].([]any)
		ids := make([]any, len(files))
		for i, file := range files {
			ids[i] = file.(map[string]any)["id"]
		}

		return ids
	}

	equal(t, list("name = 'Budget'", ""), []any{"s1", "d"})
	equal(t, list("name = 'Budget' AND mimeType != 'application/vnd.google-apps.document'", ""), []any{"s1"})
	equal(t, list("trashed = false", ""), []any{"s1", "s2", "d"})
	equal(t, list("", "&pageSize=2"), []any{"s1", "s2"})
	equal(t, list("", "&pageSize=2&pageToken=2"), []any{"d"})
	equal(t, list("", "&pageToken=99"), []any{})

	_, answer := call(t, f, "GET", "/drive/v3/files?pageSize=2", "")
	equal(t, answer["nextPageToken"], "2")
	_, answer = call(t, f, "GET", "/drive/v3/files", "")
	if _, ok := answer["nextPageToken"]; ok {
		t.Error("the last page has a next page")
	}
	f.PageSize(0)
	equal(t, list("", ""), []any{"s1"})
}

func TestTrashedFilesAreListedUnlessTheQueryLeavesThemOut(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s1", "Budget").AddSpreadsheet("s2", "Budget").
		AddFile(File{ID: "d", Name: "Budget", MimeType: "application/vnd.google-apps.document"}).
		AddFile(File{ID: "old", Name: "Budget", MimeType: "application/vnd.google-apps.document", Trashed: true}).
		Trash("s1").Trash("d").Trash("missing")

	list := func(q string) []any {
		_, answer := call(t, f, "GET", "/drive/v3/files?q="+url.QueryEscape(q), "")
		files := answer["files"].([]any)
		ids := make([]any, len(files))
		for i, file := range files {
			ids[i] = file.(map[string]any)["id"]
		}

		return ids
	}

	equal(t, list("name = 'Budget'"), []any{"s1", "s2", "d", "old"})
	equal(t, list("name = 'Budget' and trashed = false"), []any{"s2"})
	equal(t, list("trashed = true"), []any{"s1", "d", "old"})

	// The Sheets API still opens a trashed spreadsheet.
	if status, _ := call(t, f, "GET", "/v4/spreadsheets/s1", ""); status != 200 {
		t.Errorf("got %d", status)
	}
}

func TestTheTokenEndpoint(t *testing.T) {
	f := NewServer(t)

	status, answer := call(t, f, "POST", "/token", "grant_type=refresh_token&refresh_token=r")
	equal(t, status, 200)
	equal(t, answer["access_token"], "fake-access-token-1")
	_, answer = call(t, f, "POST", "/token", "grant_type=refresh_token&refresh_token=r")
	equal(t, answer["access_token"], "fake-access-token-2")

	_, answer = call(t, f, "POST", "/token", "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer&assertion=x")
	equal(t, answer["access_token"], "fake-service-account-token")

	status, answer = call(t, f, "POST", "/token", "grant_type=password")
	equal(t, status, 400)
	equal(t, answer["error"], "unsupported_grant_type")

	f.FailRefresh("revoked")
	status, answer = call(t, f, "POST", "/token", "grant_type=refresh_token&refresh_token=r")
	equal(t, status, 400)
	equal(t, answer, map[string]any{"error": "invalid_grant", "error_description": "revoked"})
}

func TestStateHelpers(t *testing.T) {
	f := NewServer(t).AddSpreadsheet("s", "S")

	equal(t, f.SheetTitles("s"), []string{"Sheet1"})
	if f.Values("missing", "Sheet1") != nil || f.Values("s", "Missing") != nil || f.SheetTitles("missing") != nil {
		t.Error("a missing spreadsheet or sheet has values")
	}

	values := [][]any{{"a"}}
	f.AddSpreadsheet("s", "Replaced", Sheet{Title: "New", Values: values})
	values[0][0] = "changed"
	equal(t, f.Values("s", "New"), [][]any{{"a"}})
	equal(t, len(f.spreadsheets), 1)

	equal(t, f.summary(), "no requests")
	call(t, f, "GET", "/v4/spreadsheets/s", "")
	equal(t, f.summary(), "GET /v4/spreadsheets/s")
}

func TestAssertionsReportFailures(t *testing.T) {
	f := NewServer(t)
	recorder := &recordingT{TB: t}
	f.t = recorder

	f.AssertSent(func(Request) bool { return true })
	equal(t, recorder.failed, 1)

	call(t, f, "GET", "/v4/spreadsheets/s", "")
	f.AssertNotSent(func(Request) bool { return true })
	equal(t, recorder.failed, 2)

	f.AssertSent(func(Request) bool { return true })
	f.AssertNotSent(func(Request) bool { return false })
	equal(t, recorder.failed, 2)
}

type recordingT struct {
	testing.TB
	failed int
}

func (r *recordingT) Helper()               {}
func (r *recordingT) Errorf(string, ...any) { r.failed++ }
