// Package sheetstest fakes Google Sheets and Drive for an application's
// tests. Its server keeps spreadsheets in memory, answers the Sheets API v4
// and Drive API v3 calls that the sheets package makes, refreshes users'
// tokens, and records every request:
//
//	func TestTheReportListsCustomers(t *testing.T) {
//		client := tests.New(t)
//		google := sheetstest.New(t, client).AddSpreadsheet("sheet-id", "Customers", sheetstest.Sheet{
//			Title:  "Sheet1",
//			Values: [][]any{{"id", "name"}, {"1", "Taylor"}},
//		})
//
//		client.Get("/report").AssertOK().AssertSee("Taylor")
//
//		google.AssertSent(func(req sheetstest.Request) bool {
//			return req.Method == "GET" && strings.HasSuffix(req.Path, "values:batchGet")
//		})
//	}
package sheetstest

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	sheets "github.com/orhan17/laravel-google-sheets-go"
)

// Sheet is a sheet of a fake spreadsheet.
type Sheet struct {
	Title  string
	Values [][]any
}

// File is a Drive file that isn't one of the fake's spreadsheets.
type File struct {
	ID       string
	Name     string
	MimeType string
	// Trashed is true for a file in Drive's trash.
	Trashed bool
}

// Request is a request the fake received.
type Request struct {
	Method string
	// Path is the unescaped path, such as
	// /v4/spreadsheets/abc/values/'Sheet 1'!A1:append.
	Path  string
	Query url.Values
	Body  []byte
	// Token is the bearer token the request carried, or "".
	Token  string
	Header http.Header
}

// Fake is a fake Google server. It is safe for concurrent use.
type Fake struct {
	*httptest.Server
	t testing.TB

	mu           sync.Mutex
	spreadsheets []*spreadsheet
	files        []File
	requests     []Request
	failures     []failure
	refreshError string
	issued       int
	pageSize     int
}

type failure struct {
	status  int
	message string
}

type spreadsheet struct {
	id      string
	title   string
	sheets  []*sheet
	nextID  int64
	trashed bool
}

type sheet struct {
	id    int64
	title string
	rows  [][]any
}

// New starts a fake and sends the requests of the application that client
// tests to it. The fake stops when the test ends.
func New(t testing.TB, client interface{ Context() context.Context }) *Fake {
	t.Helper()

	f := NewServer(t)
	sheets.From(client.Context()).Fake(f.URL)

	return f
}

// NewServer starts a fake without installing it in an application. Point a
// client at it with (*sheets.Sheets).Fake or option.WithEndpoint: the Sheets
// API is at its URL, Drive at URL/drive/v3/, and the token endpoint at
// URL/token.
func NewServer(t testing.TB) *Fake {
	t.Helper()

	f := &Fake{t: t, pageSize: 100}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)

	return f
}

// AddSpreadsheet adds a spreadsheet with its sheets, or a sheet named Sheet1
// when none are given. The first sheet's ID is 0, the next ones' 1, 2, ....
func (f *Fake) AddSpreadsheet(id, title string, sheets ...Sheet) *Fake {
	if len(sheets) == 0 {
		sheets = []Sheet{{Title: "Sheet1"}}
	}

	s := &spreadsheet{id: id, title: title}
	for _, add := range sheets {
		rows := make([][]any, len(add.Values))
		for i, row := range add.Values {
			rows[i] = slices.Clone(row)
		}
		s.sheets = append(s.sheets, &sheet{id: s.nextID, title: add.Title, rows: rows})
		s.nextID++
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.spreadsheets = slices.DeleteFunc(f.spreadsheets, func(other *spreadsheet) bool { return other.id == id })
	f.spreadsheets = append(f.spreadsheets, s)

	return f
}

// AddFile adds a Drive file that isn't a spreadsheet, such as a document,
// which listing spreadsheets leaves out.
func (f *Fake) AddFile(file File) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, file)

	return f
}

// Trash moves the spreadsheet or file with id to Drive's trash. As in
// Drive, a listing still finds it unless its query says trashed = false, and
// the Sheets API still opens it.
func (f *Fake) Trash(id string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.find(id); s != nil {
		s.trashed = true
	}
	for i := range f.files {
		if f.files[i].ID == id {
			f.files[i].Trashed = true
		}
	}

	return f
}

// PageSize sets how many files a page of a Drive listing holds, 100 unless
// set.
func (f *Fake) PageSize(size int) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageSize = max(size, 1)

	return f
}

// Fail makes the next request to the Sheets or Drive API fail with status
// and message, as Google's errors do. Each call adds one failure.
func (f *Fake) Fail(status int, message string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, failure{status: status, message: message})

	return f
}

// FailRefresh makes refreshing a user's token fail with an invalid_grant
// error and description, as when the user revoked the application.
func (f *Fake) FailRefresh(description string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshError = description

	return f
}

// Values returns the values of a sheet, with empty cells at the end of rows
// and empty rows at the end left out, or nil when there is no such sheet.
func (f *Fake) Values(spreadsheetID, title string) [][]any {
	f.mu.Lock()
	defer f.mu.Unlock()

	s := f.find(spreadsheetID)
	if s == nil {
		return nil
	}
	sh := s.named(title)
	if sh == nil {
		return nil
	}

	return sh.read(area{r2: -1, c2: -1}, sheets.Rows, sheets.UnformattedValue)
}

// SheetTitles returns the titles of a spreadsheet's sheets in order.
func (f *Fake) SheetTitles(spreadsheetID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	s := f.find(spreadsheetID)
	if s == nil {
		return nil
	}
	titles := make([]string, len(s.sheets))
	for i, sh := range s.sheets {
		titles[i] = sh.title
	}

	return titles
}

// Requests returns the requests the fake received, in order.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.requests)
}

// AssertSent fails the test unless match returns true for a request.
func (f *Fake) AssertSent(match func(req Request) bool) {
	f.t.Helper()
	if !slices.ContainsFunc(f.Requests(), match) {
		f.t.Errorf("sheetstest: no request matched; the fake received %s", f.summary())
	}
}

// AssertNotSent fails the test if match returns true for a request.
func (f *Fake) AssertNotSent(match func(req Request) bool) {
	f.t.Helper()
	if slices.ContainsFunc(f.Requests(), match) {
		f.t.Errorf("sheetstest: a request matched; the fake received %s", f.summary())
	}
}

func (f *Fake) summary() string {
	requests := f.Requests()
	if len(requests) == 0 {
		return "no requests"
	}
	lines := make([]string, len(requests))
	for i, req := range requests {
		lines[i] = req.Method + " " + req.Path
	}

	return strings.Join(lines, ", ")
}

func (f *Fake) find(id string) *spreadsheet {
	for _, s := range f.spreadsheets {
		if s.id == id {
			return s
		}
	}

	return nil
}

func (s *spreadsheet) named(title string) *sheet {
	for _, sh := range s.sheets {
		if sh.title == title {
			return sh
		}
	}

	return nil
}

// apiError is an error the fake answers with, shaped as Google's.
type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return e.message }

func errorf(status int, format string, args ...any) *apiError {
	return &apiError{status: status, message: fmt.Sprintf(format, args...)}
}

var statuses = map[int]string{
	400: "INVALID_ARGUMENT",
	401: "UNAUTHENTICATED",
	403: "PERMISSION_DENIED",
	404: "NOT_FOUND",
	409: "ALREADY_EXISTS",
	429: "RESOURCE_EXHAUSTED",
	500: "INTERNAL",
	503: "UNAVAILABLE",
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, body)
}

func writeError(w http.ResponseWriter, err *apiError) {
	status, ok := statuses[err.status]
	if !ok {
		status = "UNKNOWN"
	}
	writeJSON(w, err.status, map[string]any{"error": map[string]any{
		"code":    err.status,
		"message": err.message,
		"status":  status,
		"errors":  []any{map[string]any{"message": err.message, "domain": "global", "reason": "badRequest"}},
	}})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path, _ := url.PathUnescape(r.URL.EscapedPath())

	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, Request{
		Method: r.Method,
		Path:   path,
		Query:  r.URL.Query(),
		Body:   body,
		Token:  strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
		Header: r.Header.Clone(),
	})

	if r.URL.Path == "/token" {
		f.token(w, r, body)
		return
	}
	if len(f.failures) > 0 {
		failed := f.failures[0]
		f.failures = f.failures[1:]
		writeError(w, &apiError{status: failed.status, message: failed.message})
		return
	}

	answer, err := f.route(r, body)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

func (f *Fake) route(r *http.Request, body []byte) (any, *apiError) {
	if r.URL.Path == "/drive/v3/files" && r.Method == http.MethodGet {
		return f.listFiles(r.URL.Query())
	}

	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/v4/spreadsheets/")
	if !ok {
		return nil, errorf(404, "The fake has no %s %s.", r.Method, r.URL.Path)
	}
	segments := strings.Split(rest, "/")
	for i, segment := range segments {
		segments[i], _ = url.PathUnescape(segment)
	}

	switch {
	case len(segments) == 1 && r.Method == http.MethodGet:
		return f.get(segments[0], r.URL.Query()["ranges"])
	case len(segments) == 1 && r.Method == http.MethodPost && strings.HasSuffix(segments[0], ":batchUpdate"):
		return f.batchUpdate(strings.TrimSuffix(segments[0], ":batchUpdate"), body)
	case len(segments) == 2 && segments[1] == "values:batchGet" && r.Method == http.MethodGet:
		return f.batchGet(segments[0], r.URL.Query())
	case len(segments) == 2 && segments[1] == "values:batchUpdate" && r.Method == http.MethodPost:
		return f.batchUpdateValues(segments[0], body)
	case len(segments) == 3 && segments[1] == "values" && r.Method == http.MethodPost:
		i := strings.LastIndex(segments[2], ":")
		if i < 0 {
			break
		}
		a1, action := segments[2][:i], segments[2][i+1:]
		switch action {
		case "append":
			return f.append(segments[0], a1, r.URL.Query(), body)
		case "clear":
			return f.clear(segments[0], a1)
		}
	}

	return nil, errorf(404, "The fake has no %s %s.", r.Method, r.URL.Path)
}

func (f *Fake) spreadsheet(id string) (*spreadsheet, *apiError) {
	s := f.find(id)
	if s == nil {
		return nil, errorf(404, "Requested entity was not found.")
	}

	return s, nil
}

func (f *Fake) get(id string, ranges []string) (any, *apiError) {
	s, err := f.spreadsheet(id)
	if err != nil {
		return nil, err
	}

	selected := s.sheets
	if len(ranges) > 0 {
		selected = nil
		for _, a1 := range ranges {
			sh, _, err := s.parse(a1)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(selected, sh) {
				selected = append(selected, sh)
			}
		}
	}

	list := make([]any, 0, len(selected))
	for _, sh := range selected {
		list = append(list, map[string]any{"properties": s.properties(sh)})
	}

	return map[string]any{
		"spreadsheetId": s.id,
		"properties": map[string]any{
			"title":      s.title,
			"locale":     "en_US",
			"autoRecalc": "ON_CHANGE",
			"timeZone":   "Etc/GMT",
		},
		"sheets":         list,
		"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/" + s.id + "/edit",
	}, nil
}

func (s *spreadsheet) properties(sh *sheet) map[string]any {
	rows, columns := sh.size()

	return map[string]any{
		"sheetId":        sh.id,
		"title":          sh.title,
		"index":          slices.Index(s.sheets, sh),
		"sheetType":      "GRID",
		"gridProperties": map[string]any{"rowCount": rows, "columnCount": columns},
	}
}

func (f *Fake) batchGet(id string, query url.Values) (any, *apiError) {
	s, err := f.spreadsheet(id)
	if err != nil {
		return nil, err
	}

	ranges := []any{}
	for _, a1 := range query["ranges"] {
		sh, at, err := s.parse(a1)
		if err != nil {
			return nil, err
		}
		dimension := cmp.Or(query.Get("majorDimension"), sheets.Rows)
		valueRange := map[string]any{
			"range":          sh.a1(at),
			"majorDimension": dimension,
		}
		if values := sh.read(at, dimension, query.Get("valueRenderOption")); len(values) > 0 {
			valueRange["values"] = values
		}
		ranges = append(ranges, valueRange)
	}

	return map[string]any{"spreadsheetId": s.id, "valueRanges": ranges}, nil
}

type valueRange struct {
	Range  string  `json:"range"`
	Values [][]any `json:"values"`
}

func (f *Fake) batchUpdateValues(id string, body []byte) (any, *apiError) {
	s, err := f.spreadsheet(id)
	if err != nil {
		return nil, err
	}

	var request struct {
		ValueInputOption string       `json:"valueInputOption"`
		Data             []valueRange `json:"data"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, errorf(400, "Invalid JSON payload received.")
	}
	if request.ValueInputOption == "" {
		return nil, errorf(400, "'valueInputOption' is required but not specified")
	}

	responses := []any{}
	var rows, columns, cells int
	for _, data := range request.Data {
		sh, at, err := s.parse(data.Range)
		if err != nil {
			return nil, err
		}
		updated := sh.write(at.r1, at.c1, data.Values, request.ValueInputOption)
		responses = append(responses, updated.answer(s.id))
		rows += updated.rows
		columns += updated.columns
		cells += updated.cells
	}

	return map[string]any{
		"spreadsheetId":       s.id,
		"totalUpdatedRows":    rows,
		"totalUpdatedColumns": columns,
		"totalUpdatedCells":   cells,
		"totalUpdatedSheets":  len(request.Data),
		"responses":           responses,
	}, nil
}

func (f *Fake) append(id, a1 string, query url.Values, body []byte) (any, *apiError) {
	s, err := f.spreadsheet(id)
	if err != nil {
		return nil, err
	}
	sh, at, err := s.parse(a1)
	if err != nil {
		return nil, err
	}

	var request valueRange
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, errorf(400, "Invalid JSON payload received.")
	}
	input := query.Get("valueInputOption")
	if input == "" {
		return nil, errorf(400, "'valueInputOption' is required but not specified")
	}

	// The table is the first run of rows with a value in the range's
	// columns, from the range's first row on.
	top, last := -1, -1
	for r := at.r1; r < len(sh.rows); r++ {
		filled := slices.ContainsFunc(sh.rows[r][min(at.c1, len(sh.rows[r])):], func(value any) bool { return !empty(value) })
		if filled && top < 0 {
			top = r
		}
		if top >= 0 && !filled {
			break
		}
		if filled {
			last = r
		}
	}
	start := max(last+1, at.r1)
	if query.Get("insertDataOption") == sheets.InsertRows && start < len(sh.rows) {
		sh.rows = slices.Insert(sh.rows, start, make([][]any, len(request.Values))...)
	}

	answer := map[string]any{"spreadsheetId": s.id}
	if last >= 0 {
		_, columns := sh.size()
		answer["tableRange"] = sh.a1(area{r1: top, c1: at.c1, r2: last, c2: columns - 1})
	}
	answer["updates"] = sh.write(start, at.c1, request.Values, input).answer(s.id)

	return answer, nil
}

func (f *Fake) clear(id, a1 string) (any, *apiError) {
	s, err := f.spreadsheet(id)
	if err != nil {
		return nil, err
	}
	sh, at, err := s.parse(a1)
	if err != nil {
		return nil, err
	}

	for r := at.r1; r < len(sh.rows) && (at.r2 < 0 || r <= at.r2); r++ {
		for c := at.c1; c < len(sh.rows[r]) && (at.c2 < 0 || c <= at.c2); c++ {
			sh.rows[r][c] = nil
		}
	}

	return map[string]any{"spreadsheetId": s.id, "clearedRange": sh.a1(at)}, nil
}

func (f *Fake) batchUpdate(id string, body []byte) (any, *apiError) {
	s, err := f.spreadsheet(id)
	if err != nil {
		return nil, err
	}

	var request struct {
		Requests []struct {
			AddSheet *struct {
				Properties struct {
					Title string `json:"title"`
				} `json:"properties"`
			} `json:"addSheet"`
			DeleteSheet *struct {
				SheetID int64 `json:"sheetId"`
			} `json:"deleteSheet"`
			UpdateSheetProperties *struct {
				Properties struct {
					SheetID int64  `json:"sheetId"`
					Title   string `json:"title"`
				} `json:"properties"`
				Fields string `json:"fields"`
			} `json:"updateSheetProperties"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, errorf(400, "Invalid JSON payload received.")
	}

	// Google applies all the requests or none.
	before, titles, nextID := slices.Clone(s.sheets), make([]string, len(s.sheets)), s.nextID
	for i, sh := range s.sheets {
		titles[i] = sh.title
	}
	undo := func() {
		s.sheets, s.nextID = before, nextID
		for i, sh := range before {
			sh.title = titles[i]
		}
	}

	replies := []any{}
	for i, req := range request.Requests {
		reply, err := apply(i, func() (any, *apiError) {
			switch {
			case req.AddSheet != nil:
				return s.addSheet(req.AddSheet.Properties.Title)
			case req.DeleteSheet != nil:
				return s.deleteSheet(req.DeleteSheet.SheetID)
			case req.UpdateSheetProperties != nil:
				update := req.UpdateSheetProperties
				return s.renameSheet(update.Properties.SheetID, update.Properties.Title, update.Fields)
			}

			// The fake doesn't model other requests, such as formatting,
			// and answers them as Google does most of them.
			return map[string]any{}, nil
		})
		if err != nil {
			undo()
			return nil, err
		}
		replies = append(replies, reply)
	}

	return map[string]any{"spreadsheetId": s.id, "replies": replies}, nil
}

// apply runs the request at index i, naming it in its error.
func apply(i int, do func() (any, *apiError)) (any, *apiError) {
	reply, err := do()
	if err != nil {
		err.message = fmt.Sprintf("Invalid requests[%d]: %s", i, err.message)
	}

	return reply, err
}

func (s *spreadsheet) addSheet(title string) (any, *apiError) {
	if title == "" {
		title = fmt.Sprintf("Sheet%d", len(s.sheets)+1)
	}
	if s.named(title) != nil {
		return nil, errorf(400, "A sheet with the name %q already exists. Please enter another name.", title)
	}
	sh := &sheet{id: s.nextID, title: title}
	s.nextID++
	s.sheets = append(s.sheets, sh)

	return map[string]any{"addSheet": map[string]any{"properties": s.properties(sh)}}, nil
}

func (s *spreadsheet) deleteSheet(id int64) (any, *apiError) {
	i := slices.IndexFunc(s.sheets, func(sh *sheet) bool { return sh.id == id })
	if i < 0 {
		return nil, errorf(400, "No grid with id: %d", id)
	}
	if len(s.sheets) == 1 {
		return nil, errorf(400, "You can't remove all the sheets in a document.")
	}
	s.sheets = slices.Delete(slices.Clone(s.sheets), i, i+1)

	return map[string]any{}, nil
}

func (s *spreadsheet) renameSheet(id int64, title, fields string) (any, *apiError) {
	i := slices.IndexFunc(s.sheets, func(sh *sheet) bool { return sh.id == id })
	if i < 0 {
		return nil, errorf(400, "No grid with id: %d", id)
	}
	if !slices.Contains(strings.Split(fields, ","), "title") {
		return map[string]any{}, nil
	}
	if other := s.named(title); other != nil && other.id != id {
		return nil, errorf(400, "A sheet with the name %q already exists. Please enter another name.", title)
	}
	s.sheets[i].title = title

	return map[string]any{}, nil
}

// The Drive files list.

var clause = regexp.MustCompile(`^\s*(\w+)\s*(=|!=)\s*(?:'((?:[^'\\]|\\.)*)'|(true|false))\s*$`)

func (f *Fake) listFiles(query url.Values) (any, *apiError) {
	type match struct {
		field, op, value string
	}
	var matches []match
	if q := strings.TrimSpace(query.Get("q")); q != "" {
		for _, part := range regexp.MustCompile(`(?i)\s+and\s+`).Split(q, -1) {
			m := clause.FindStringSubmatch(part)
			if m == nil {
				return nil, errorf(400, "Invalid Value")
			}
			value := m[4]
			if m[4] == "" {
				value = strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(m[3])
			}
			matches = append(matches, match{field: m[1], op: m[2], value: value})
		}
	}

	all := make([]File, 0, len(f.spreadsheets)+len(f.files))
	for _, s := range f.spreadsheets {
		all = append(all, File{ID: s.id, Name: s.title, MimeType: "application/vnd.google-apps.spreadsheet", Trashed: s.trashed})
	}
	all = append(all, f.files...)

	var found []File
	for _, file := range all {
		keep := true
		for _, m := range matches {
			var got string
			switch m.field {
			case "name":
				got = file.Name
			case "mimeType":
				got = file.MimeType
			case "trashed":
				got = strconv.FormatBool(file.Trashed)
			default:
				return nil, errorf(400, "Invalid Value")
			}
			if (got == m.value) != (m.op == "=") {
				keep = false
			}
		}
		if keep {
			found = append(found, file)
		}
	}

	size := f.pageSize
	if n, err := strconv.Atoi(query.Get("pageSize")); err == nil && n > 0 {
		size = min(n, size)
	}
	offset, _ := strconv.Atoi(query.Get("pageToken"))
	offset = min(max(offset, 0), len(found))
	end := min(offset+size, len(found))

	files := make([]any, 0, end-offset)
	for _, file := range found[offset:end] {
		files = append(files, map[string]any{"kind": "drive#file", "id": file.ID, "name": file.Name, "mimeType": file.MimeType})
	}
	answer := map[string]any{"kind": "drive#fileList", "incompleteSearch": false, "files": files}
	if end < len(found) {
		answer["nextPageToken"] = strconv.Itoa(end)
	}

	return answer, nil
}

// The token endpoint.

func (f *Fake) token(w http.ResponseWriter, r *http.Request, body []byte) {
	form, _ := url.ParseQuery(string(body))
	switch form.Get("grant_type") {
	case "refresh_token":
		if f.refreshError != "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": f.refreshError})
			return
		}
		f.issued++
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": fmt.Sprintf("fake-access-token-%d", f.issued),
			"expires_in":   3599,
			"token_type":   "Bearer",
		})
	case "urn:ietf:params:oauth:grant-type:jwt-bearer":
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": "fake-service-account-token",
			"expires_in":   3599,
			"token_type":   "Bearer",
		})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
	}
}

// A1 notation.

// area is a rectangle of cells, from 0. r2 and c2 are -1 when the area
// reaches the end of the sheet.
type area struct {
	r1, c1, r2, c2 int
}

// parse finds the sheet and the cells of a1.
func (s *spreadsheet) parse(a1 string) (*sheet, area, *apiError) {
	invalid := errorf(400, "Unable to parse range: %s", a1)
	if len(s.sheets) == 0 {
		return nil, area{}, invalid
	}

	var title, cells string
	switch {
	case strings.HasPrefix(a1, "'"):
		end := -1
		for i := 1; i < len(a1); i++ {
			if a1[i] != '\'' {
				continue
			}
			if i+1 < len(a1) && a1[i+1] == '\'' {
				i++
				continue
			}
			end = i
			break
		}
		if end < 0 {
			return nil, area{}, invalid
		}
		title = strings.ReplaceAll(a1[1:end], "''", "'")
		rest := a1[end+1:]
		if rest != "" {
			if rest[0] != '!' {
				return nil, area{}, invalid
			}
			cells = rest[1:]
		}
	case strings.Contains(a1, "!"):
		i := strings.LastIndex(a1, "!")
		title, cells = a1[:i], a1[i+1:]
	case s.named(a1) != nil:
		title = a1
	default:
		title, cells = s.sheets[0].title, a1
	}

	sh := s.named(title)
	if sh == nil {
		return nil, area{}, invalid
	}
	at, ok := cellsOf(cells)
	if !ok {
		return nil, area{}, invalid
	}

	return sh, at, nil
}

// cellsOf parses "A1", "A1:B2", "A:B", "2:3" or "" (the whole sheet).
func cellsOf(cells string) (area, bool) {
	if cells == "" {
		return area{r2: -1, c2: -1}, true
	}
	parts := strings.Split(cells, ":")
	if len(parts) > 2 {
		return area{}, false
	}

	r1, c1, ok := cell(parts[0])
	if !ok {
		return area{}, false
	}
	r2, c2 := r1, c1
	if len(parts) == 2 {
		if r2, c2, ok = cell(parts[1]); !ok {
			return area{}, false
		}
	}

	return area{r1: max(r1, 0), c1: max(c1, 0), r2: r2, c2: c2}, true
}

// cell parses a cell such as "B3" into its row and column from 0, -1 for
// one that is left out, as in "B" or "3".
func cell(ref string) (row, column int, ok bool) {
	ref = strings.ToUpper(strings.ReplaceAll(ref, "$", ""))
	letters := strings.IndexFunc(ref, func(r rune) bool { return !unicode.IsLetter(r) })
	if letters < 0 {
		letters = len(ref)
	}
	if ref == "" {
		return 0, 0, false
	}

	column = -1
	for _, r := range ref[:letters] {
		if r < 'A' || r > 'Z' {
			return 0, 0, false
		}
		column = (column+1)*26 + int(r-'A')
	}

	row = -1
	if digits := ref[letters:]; digits != "" {
		n, err := strconv.Atoi(digits)
		if err != nil || n < 1 {
			return 0, 0, false
		}
		row = n - 1
	}

	return row, column, true
}

func columnName(column int) string {
	name := ""
	for column >= 0 {
		name = string(rune('A'+column%26)) + name
		column = column/26 - 1
	}

	return name
}

// size is the sheet's grid: at least Google's default of 1000 rows and 26
// columns.
func (sh *sheet) size() (rows, columns int) {
	rows, columns = max(len(sh.rows), 1000), 26
	for _, row := range sh.rows {
		columns = max(columns, len(row))
	}

	return rows, columns
}

// a1 writes at in A1 notation, with the sheet's title.
func (sh *sheet) a1(at area) string {
	rows, columns := sh.size()
	r2, c2 := at.r2, at.c2
	if r2 < 0 {
		r2 = rows - 1
	}
	if c2 < 0 {
		c2 = columns - 1
	}

	title := sh.title
	if strings.ContainsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) {
		title = "'" + strings.ReplaceAll(title, "'", "''") + "'"
	}
	start := fmt.Sprintf("%s%d", columnName(at.c1), at.r1+1)
	end := fmt.Sprintf("%s%d", columnName(c2), r2+1)
	if start == end {
		return title + "!" + start
	}

	return title + "!" + start + ":" + end
}

// read returns the values in at, rendered as option asks, with empty cells
// at the end of rows and empty rows at the end left out.
func (sh *sheet) read(at area, dimension, option string) [][]any {
	_, columns := sh.size()
	r2, c2 := at.r2, at.c2
	if r2 < 0 {
		r2 = len(sh.rows) - 1
	}
	if c2 < 0 {
		c2 = columns - 1
	}

	var grid [][]any
	for r := at.r1; r <= r2; r++ {
		line := make([]any, 0, max(c2-at.c1+1, 0))
		for c := at.c1; c <= c2; c++ {
			var value any
			if r < len(sh.rows) && c < len(sh.rows[r]) {
				value = sh.rows[r][c]
			}
			line = append(line, value)
		}
		grid = append(grid, line)
	}
	if dimension == sheets.Columns {
		grid = transpose(grid)
	}

	values := [][]any{}
	for _, line := range grid {
		end := len(line)
		for end > 0 && empty(line[end-1]) {
			end--
		}
		row := make([]any, end)
		for i, value := range line[:end] {
			row[i] = render(value, option)
		}
		values = append(values, row)
	}
	for len(values) > 0 && len(values[len(values)-1]) == 0 {
		values = values[:len(values)-1]
	}

	return values
}

func transpose(grid [][]any) [][]any {
	if len(grid) == 0 {
		return nil
	}
	out := make([][]any, len(grid[0]))
	for c := range out {
		out[c] = make([]any, len(grid))
		for r := range grid {
			out[c][r] = grid[r][c]
		}
	}

	return out
}

// updated is what a write changed.
type updated struct {
	a1                   string
	rows, columns, cells int
}

func (u updated) answer(spreadsheetID string) map[string]any {
	return map[string]any{
		"spreadsheetId":  spreadsheetID,
		"updatedRange":   u.a1,
		"updatedRows":    u.rows,
		"updatedColumns": u.columns,
		"updatedCells":   u.cells,
	}
}

// write puts values from row r and column c, skipping nil cells, as Google
// does.
func (sh *sheet) write(r, c int, values [][]any, input string) updated {
	var u updated
	for i, line := range values {
		for j, value := range line {
			if value == nil {
				continue
			}
			for len(sh.rows) <= r+i {
				sh.rows = append(sh.rows, nil)
			}
			for len(sh.rows[r+i]) <= c+j {
				sh.rows[r+i] = append(sh.rows[r+i], nil)
			}
			sh.rows[r+i][c+j] = parse(value, input)
			u.cells++
		}
		u.columns = max(u.columns, len(line))
	}
	u.rows = len(values)
	u.a1 = sh.a1(area{r1: r, c1: c, r2: r + max(u.rows, 1) - 1, c2: c + max(u.columns, 1) - 1})

	return u
}

// parse stores value as Google would with the input option: USER_ENTERED
// turns numbers and booleans typed as text into numbers and booleans.
func parse(value any, input string) any {
	text, ok := value.(string)
	if !ok || input != sheets.UserEntered {
		return value
	}
	if n, err := strconv.ParseFloat(text, 64); err == nil {
		return n
	}
	switch strings.ToUpper(text) {
	case "TRUE":
		return true
	case "FALSE":
		return false
	}

	return text
}

// render returns value as Google renders it: as text for FORMATTED_VALUE,
// the default, and as stored otherwise.
func render(value any, option string) any {
	if option != "" && option != sheets.FormattedValue {
		if value == nil {
			return ""
		}
		return value
	}
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		return strings.ToUpper(strconv.FormatBool(v))
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func empty(value any) bool {
	return value == nil || value == ""
}
