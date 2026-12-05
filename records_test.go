package sheets_test

import (
	"testing"

	sheets "github.com/orhan17/laravel-google-sheets-go"
)

func TestCombineKeysRowsByTheHeader(t *testing.T) {
	records := sheets.Combine([]any{"id", "name", nil, 4.0}, [][]any{
		{"1", "name1", "x", "y", "past the header"},
		{"2"},
		nil,
	})

	equal(t, records, sheets.Records{
		{"id": "1", "name": "name1", "": "x", "4": "y"},
		{"id": "2", "name": "", "": "", "4": ""},
		{"id": "", "name": "", "": "", "4": ""},
	})
}

func TestCombineOfNothingIsEmpty(t *testing.T) {
	records := sheets.Combine(nil, nil)
	if records == nil || len(records) != 0 {
		t.Errorf("got %#v", records)
	}
	equal(t, sheets.Combine(nil, [][]any{{"a"}}), sheets.Records{{}})
}

var people = sheets.Records{
	{"id": 1.0, "name": "Taylor", "role": "admin"},
	{"id": "2", "name": "Abigail", "role": "user"},
	{"id": "3", "name": "Jess", "role": "user"},
}

func TestRecordHelpers(t *testing.T) {
	equal(t, people.Pluck("name"), []any{"Taylor", "Abigail", "Jess"})
	equal(t, people.Pluck("missing"), []any{nil, nil, nil})
	equal(t, people.Where("role", "user").Pluck("name"), []any{"Abigail", "Jess"})
	equal(t, people.Where("id", 1).Pluck("name"), []any{"Taylor"})
	equal(t, people.Where("id", "9"), sheets.Records{})
	equal(t, people.Filter(func(r sheets.Record) bool { return r.String("name") != "Jess" }).Pluck("id"), []any{1.0, "2"})
	equal(t, people.Filter(nil), sheets.Records{})

	keyed := people.KeyBy("role")
	equal(t, len(keyed), 2)
	equal(t, keyed["user"].String("name"), "Jess")
	equal(t, people.KeyBy("id")["1"].String("name"), "Taylor")

	equal(t, people[0].String("id"), "1")
	equal(t, people[0].String("missing"), "")
	equal(t, sheets.Record{"yes": true}.String("yes"), "true")
}

func TestOrderPutsValuesInTheHeadersColumns(t *testing.T) {
	rows := sheets.Order([]any{"id", "name", "mail"}, []map[string]any{
		{"mail": "m", "id": 1, "extra": "x"},
		{"name": nil},
		nil,
	})

	equal(t, rows, [][]any{{1, "", "m"}, {"", "", ""}, {"", "", ""}})
	if rows := sheets.Order(nil, nil); rows == nil || len(rows) != 0 {
		t.Errorf("got %#v", rows)
	}
}

func TestRangesCombineTheSheetAndTheRange(t *testing.T) {
	client := sheets.Spreadsheet(book)

	for _, test := range []struct {
		client *sheets.Client
		want   string
	}{
		{client, ""},
		{client.Sheet("Sheet 1"), "'Sheet 1'"},
		{client.Sheet("Bob's"), "'Bob''s'"},
		{client.Sheet("'Quoted'"), "'''Quoted'''"},
		{client.Sheet("Sheet 1").Range("A1:B2"), "'Sheet 1'!A1:B2"},
		{client.Sheet("Sheet 1").Range("  "), "'Sheet 1'"},
		{client.Sheet("Sheet 1").Range("Other!A1"), "Other!A1"},
		{client.Range("A1:B2"), "A1:B2"},
	} {
		if got := test.client.Ranges(); got != test.want {
			t.Errorf("%s: got %q, want %q", test.client, got, test.want)
		}
	}
}
