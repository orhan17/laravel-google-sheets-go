package sheets_test

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth/social"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"

	sheets "github.com/orhan17/laravel-google-sheets-go"
	"github.com/orhan17/laravel-google-sheets-go/sheetstest"
)

// noADC keeps Application Default Credentials from finding anything on the
// machine or on the network: no key file, no gcloud credentials, and a
// metadata server that refuses connections.
func noADC(t *testing.T) {
	t.Helper()
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")
}

// Finding 1: credentials set in a configure function turn the service
// account on.

func TestCredentialsSetInCodeTurnTheServiceAccountOn(t *testing.T) {
	noADC(t)
	fake := spreadsheetFake(t)
	key := serviceAccountKey(fake.URL + "/token")
	client := newApp(t, sheets.New(endpoints(fake), func(cfg *sheets.Config) {
		cfg.Credentials = sheets.Secret(key)
	}), laraveltest.Env(map[string]string{"GOOGLE_DEVELOPER_KEY": "AIza-key"}))

	if !sheets.From(client.Context()).Config().ServiceAccount {
		t.Error("credentials set in code leave the service account off")
	}
	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
		t.Fatal(err)
	}
	assertServiceAccount(t, fake)
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Query.Has("key") })
}

func TestTheServiceAccountSwitchStillWins(t *testing.T) {
	noADC(t)
	key := serviceAccountKey("https://oauth2.googleapis.com/token")

	for name, test := range map[string]struct {
		env       map[string]string
		configure func(cfg *sheets.Config)
		want      bool
	}{
		"env off, key in code": {
			env:       map[string]string{"GOOGLE_SERVICE_ENABLED": "false"},
			configure: func(cfg *sheets.Config) { cfg.Credentials = sheets.Secret(key) },
		},
		"code turns it off": {
			env:       map[string]string{"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": key},
			configure: func(cfg *sheets.Config) { cfg.ServiceAccount = false },
		},
		"code turns it on for ADC": {
			configure: func(cfg *sheets.Config) { cfg.ServiceAccount = true },
			want:      true,
		},
		"code removes the key": {
			env:       map[string]string{"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": key},
			configure: func(cfg *sheets.Config) { cfg.Credentials = "" },
		},
	} {
		client := newApp(t, sheets.New(test.configure), laraveltest.Env(test.env))
		if got := sheets.From(client.Context()).Config().ServiceAccount; got != test.want {
			t.Errorf("%s: ServiceAccount is %t", name, got)
		}
	}
}

// Finding 2: unformatted numbers keep their digits as text.

func TestUnformattedNumbersKeepTheirDigits(t *testing.T) {
	client, fake := fakeApp(t)
	fake.AddSpreadsheet("big", "Big", sheetstest.Sheet{Title: "Sales", Values: [][]any{
		{"id", "amount", 2026.0},
		{1234567.0, 1500000.0, "x"},
		{12.0, 0.5, "y"},
	}})

	records, err := sheets.Spreadsheet("big").Sheet("Sales").ValueRenderOption(sheets.UnformattedValue).Records(client.Context())
	if err != nil {
		t.Fatal(err)
	}

	keyed := records.KeyBy("id")
	if _, ok := keyed["1234567"]; !ok || len(keyed) != 2 {
		t.Errorf("KeyBy: got %v", keyed)
	}
	equal(t, len(records.Where("id", 1234567)), 1)
	equal(t, len(records.Where("id", "1234567")), 1)
	equal(t, len(records.Where("id", 1234567.0)), 1)
	equal(t, records[0].String("amount"), "1500000")
	equal(t, records[1].String("amount"), "0.5")
	equal(t, records[0].String("2026"), "x")

	equal(t, sheets.Record{"n": float32(16777216)}.String("n"), "16777216")
	equal(t, sheets.Record{"n": float32(0.1)}.String("n"), "0.1")
	equal(t, sheets.Record{"n": 1e21}.String("n"), "1000000000000000000000")
	equal(t, sheets.Order([]any{1234567.0}, []map[string]any{{"1234567": "v"}}), [][]any{{"v"}})
}

// Finding 3: Drive listings leave trashed spreadsheets out and include
// shared drives.

func TestTrashedSpreadsheetsAreLeftOut(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()
	fake.AddSpreadsheet("old", "Reports").Trash("old").AddSpreadsheet("new", "Reports")

	found, err := sheets.SpreadsheetByTitle(ctx, "Reports")
	if err != nil || found.SpreadsheetID() != "new" {
		t.Fatalf("got %v, %v", found, err)
	}

	list, err := sheets.SpreadsheetList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, list, map[string]string{book: "Shop", "new": "Reports"})

	for _, req := range fake.Requests() {
		if req.Path != "/drive/v3/files" {
			continue
		}
		if !strings.Contains(req.Query.Get("q"), "trashed = false") ||
			req.Query.Get("supportsAllDrives") != "true" || req.Query.Get("includeItemsFromAllDrives") != "true" {
			t.Errorf("got %v", req.Query)
		}
	}
}

// Finding 4: Subject works with Application Default Credentials, or fails
// loudly.

func TestTheSubjectIsDelegatedWithApplicationDefaultCredentials(t *testing.T) {
	noADC(t)
	fake := spreadsheetFake(t)
	key := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(key, []byte(serviceAccountKey(fake.URL+"/token")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", key)

	for _, env := range []map[string]string{{"GOOGLE_SERVICE_ENABLED": "true"}, {}} {
		client := newApp(t, sheets.New(endpoints(fake), func(cfg *sheets.Config) {
			cfg.Subject = "admin@example.com"
			cfg.Scopes = []string{"https://www.googleapis.com/auth/spreadsheets.readonly"}
		}), laraveltest.Env(env))

		if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
			t.Fatalf("%v: %v", env, err)
		}
	}

	grants := tokenRequests(fake)
	if len(grants) == 0 {
		t.Fatal("no token was asked for")
	}
	for _, grant := range grants {
		form := string(grant.Body)
		start := strings.Index(form, "assertion=")
		if start < 0 {
			t.Fatalf("no assertion: %s", form)
		}
		got := claims(t, strings.SplitN(form[start+len("assertion="):], "&", 2)[0])
		if got["sub"] != "admin@example.com" || got["iss"] != serviceEmail || got["scope"] != "https://www.googleapis.com/auth/spreadsheets.readonly" {
			t.Errorf("got %v", got)
		}
	}
}

func TestASubjectNeedsAServiceAccountKey(t *testing.T) {
	noADC(t)
	fake := spreadsheetFake(t)
	dir := t.TempDir()
	// An external account, whose token exchange would go to the fake, stands
	// for every kind that can't act as a user.
	external := filepath.Join(dir, "external.json")
	if err := os.WriteFile(external, []byte(`{"type": "external_account", "audience": "//iam.googleapis.com/x", `+
		`"subject_token_type": "urn:ietf:params:oauth:token-type:jwt", "token_url": "`+fake.URL+`/token", `+
		`"credential_source": {"file": "`+filepath.Join(dir, "subject-token")+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	subject := func(cfg *sheets.Config) { cfg.Subject = "admin@example.com" }

	for name, test := range map[string]struct {
		adc  string
		want string
	}{
		"metadata server or gcloud": {"", "a Subject needs a service account key: set GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION"},
		"external_account":          {external, `a Subject needs a service account key, but GOOGLE_APPLICATION_CREDENTIALS holds a "external_account"`},
		"not JSON":                  {bad, "GOOGLE_APPLICATION_CREDENTIALS isn't a JSON credentials file"},
		"missing file":              {filepath.Join(t.TempDir(), "missing.json"), "a Subject needs a service account key, but the file GOOGLE_APPLICATION_CREDENTIALS names can't be read"},
	} {
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", test.adc)
		client := newApp(t, sheets.New(endpoints(fake), subject))

		_, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context())
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "user-secret") || strings.Contains(err.Error(), "user-refresh")) {
			t.Errorf("%s: the error shows the key: %v", name, err)
		}
	}
	if requests := fake.Requests(); len(requests) != 0 {
		t.Errorf("sent %d requests", len(requests))
	}

	// gcloud's user credentials can't act as another user either.

	_, err := laravel.New(laravel.Options{
		Config: laraveltest.Config(),
		Env: config.NewEnv(map[string]string{
			"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": `{"type": "authorized_user", "client_id": "id", "client_secret": "user-secret", "refresh_token": "user-refresh"}`,
		}),
		Packages: []laravel.Package{sheets.New(subject)},
	})
	if err == nil || !strings.Contains(err.Error(), "Subject") || strings.Contains(err.Error(), "user-secret") {
		t.Errorf("an authorized_user key with a subject: got %v", err)
	}
}

// Finding 5: a refresh is bounded by a timeout, not by a stalled token
// endpoint.

func TestAStalledRefreshTimesOut(t *testing.T) {
	fake := sheetstest.NewServer(t).AddSpreadsheet(book, "Shop", sheetstest.Sheet{Title: "Customers", Values: [][]any{{"id"}}})
	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			select {
			case <-release:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}

			return
		}
		fake.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(stalled.Close)
	t.Cleanup(func() { close(release) })

	equal(t, sheets.RefreshTimeout(), 10*time.Second)
	t.Cleanup(sheets.SetRefreshTimeout(100 * time.Millisecond))
	client := newApp(t, sheets.New(), laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID":     "client-id",
		"GOOGLE_CLIENT_SECRET": "client-secret",
	}))
	sheets.From(client.Context()).Fake(stalled.URL)

	started := time.Now()
	_, err := sheets.WithToken(social.Token{Access: "old", Refresh: "user-refresh", ExpiresAt: time.Now().Add(-time.Minute)}).
		Spreadsheet(book).Sheet("Customers").All(client.Context())
	if err == nil || time.Since(started) > 3*time.Second {
		t.Errorf("got %v after %v", err, time.Since(started))
	}
	if err != nil && strings.Contains(err.Error(), "user-refresh") {
		t.Errorf("the error shows the refresh token: %v", err)
	}
}

// Finding 6: stale tokens aren't sent as if they were fine.

func TestAnExpiredTokenWithoutTheOAuthClientIsAnError(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()
	user := sheets.WithToken(social.Token{Access: "stale-access", Refresh: "user-refresh", ExpiresAt: time.Now().Add(-time.Minute)})

	_, err := user.Spreadsheet(book).Sheet("Customers").All(ctx)
	if err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") || strings.Contains(err.Error(), "stale-access") {
		t.Errorf("All: got %v", err)
	}
	if token, err := user.Token(ctx); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") {
		t.Errorf("Token: got %v, %v", token, err)
	}
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Token == "stale-access" })
}

func TestATokenThatMayStillBeValidIsSentWithoutTheOAuthClient(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	for _, token := range []social.Token{
		{Access: "fresh-access", Refresh: "user-refresh", ExpiresAt: time.Now().Add(time.Hour)},
		{Access: "fresh-access", Refresh: "user-refresh"},
		{Access: "fresh-access", ExpiresAt: time.Now().Add(-time.Minute)},
	} {
		if _, err := sheets.WithToken(token).Spreadsheet(book).Sheet("Customers").All(ctx); err != nil {
			t.Errorf("%v: %v", token.ExpiresAt, err)
		}
	}
	fake.AssertSent(func(req sheetstest.Request) bool { return req.Token == "fresh-access" })
	if len(tokenRequests(fake)) != 0 {
		t.Error("a token was refreshed without the client")
	}
}

func TestATokenWithoutAnExpiryIsRefreshedOnce(t *testing.T) {
	client, fake := fakeApp(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID":     "client-id",
		"GOOGLE_CLIENT_SECRET": "client-secret",
	}))
	ctx := client.Context()
	user := sheets.WithToken(social.Token{Access: "unknown-age", Refresh: "user-refresh"})

	for range 2 {
		if _, err := user.Spreadsheet(book).Sheet("Customers").All(ctx); err != nil {
			t.Fatal(err)
		}
	}
	equal(t, len(tokenRequests(fake)), 1)
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Token == "unknown-age" })

	token, err := user.Token(ctx)
	if err != nil || token.Access != "fake-access-token-1" || !token.ExpiresAt.After(time.Now()) {
		t.Errorf("got %v, %v", token, err)
	}
}

// Finding 7: secrets stay out of JSON and logs.

func TestSecretsStayOutOfJSONAndLogs(t *testing.T) {
	cfg := sheets.Config{
		Credentials:  `{"private_key": "PK-secret"}`,
		DeveloperKey: "AIza-secret",
		ClientID:     "client-id",
		ClientSecret: "client-secret",
	}

	var printed []string
	v1, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v2, err := jsonv2.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	printed = append(printed, string(v1), string(v2))
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		printed = append(printed, fmt.Sprintf(format, cfg), fmt.Sprintf(format, cfg.Credentials), fmt.Sprintf(format, &cfg))
	}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("config", "cfg", cfg, "key", cfg.DeveloperKey)
	slog.New(slog.NewTextHandler(&logs, nil)).Info("config", "cfg", cfg, "key", cfg.DeveloperKey)
	printed = append(printed, logs.String())

	for _, out := range printed {
		if strings.Contains(out, "PK-secret") || strings.Contains(out, "AIza-secret") || strings.Contains(out, "client-secret") ||
			!strings.Contains(out, "[redacted]") {
			t.Errorf("got %s", out)
		}
	}
	if !strings.Contains(string(v1), `"ClientID":"client-id"`) || !strings.Contains(string(v1), `"DeveloperKey":"[redacted]"`) {
		t.Errorf("JSON: got %s", v1)
	}

	empty, err := json.Marshal(sheets.Config{})
	if err != nil || strings.Contains(string(empty), "[redacted]") || !strings.Contains(string(empty), `"Credentials":""`) {
		t.Errorf("empty secrets look set: %s, %v", empty, err)
	}
	equal(t, fmt.Sprint(sheets.Secret("")), "")
	equal(t, fmt.Sprintf("%#v", sheets.Secret("x")), `sheets.Secret("[redacted]")`)
	equal(t, string(sheets.Secret("still usable")), "still usable")
}

// Finding 8: sheet titles are always quoted.

func TestSheetTitlesAreAlwaysQuoted(t *testing.T) {
	client, fake := fakeApp(t)
	fake.AddSpreadsheet("odd", "Odd",
		sheetstest.Sheet{Title: "'Notes", Values: [][]any{{"note"}}},
		sheetstest.Sheet{Title: "Other", Values: [][]any{{"other"}}})
	notes := sheets.Spreadsheet("odd").Sheet("'Notes")

	equal(t, notes.Ranges(), "'''Notes'")
	equal(t, notes.Range("A1").Ranges(), "'''Notes'!A1")
	values, err := notes.All(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	equal(t, values, [][]any{{"note"}})

	// A title can't carry its own cell reference.
	equal(t, sheets.Spreadsheet("odd").Sheet("'Other'!A1").Ranges(), "'''Other''!A1'")
	if _, err := sheets.Spreadsheet("odd").Sheet("'Other'!A1").All(client.Context()); err == nil {
		t.Error("a title selected another sheet")
	}
}

// Finding 9: First and AppendRecords read one row.

// readRanges returns the ranges of the batchGet requests fake received.
func readRanges(fake *sheetstest.Fake) []string {
	var ranges []string
	for _, req := range fake.Requests() {
		if strings.HasSuffix(req.Path, "values:batchGet") {
			ranges = append(ranges, req.Query["ranges"]...)
		}
	}

	return ranges
}

func TestAppendRecordsReadsOnlyTheHeaderRow(t *testing.T) {
	client, fake := fakeApp(t)

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").AppendRecords(client.Context(), []map[string]any{{"id": "3"}}); err != nil {
		t.Fatal(err)
	}
	equal(t, readRanges(fake), []string{"'Customers'!1:1"})
	equal(t, fake.Values(book, "Customers")[3], []any{"3"})
}

func TestFirstReadsOnlyTheFirstRow(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()
	customers := sheets.Spreadsheet(book).Sheet("Customers")

	for _, test := range []struct {
		client *sheets.Client
		read   string
		want   []any
	}{
		{customers, "'Customers'!1:1", []any{"id", "name", "mail"}},
		{customers.Range("A2:C"), "'Customers'!A2:C2", []any{"1", "name1", "mail1"}},
		{customers.Range("$B$2:$C$3"), "'Customers'!B2:C2", []any{"name1", "mail1"}},
		{customers.Range("a3:b1"), "'Customers'!a1:b1", []any{"id", "name"}},
		{customers.Range("B:C"), "'Customers'!B1:C1", []any{"name", "mail"}},
		{customers.Range("3:5"), "'Customers'!3:3", []any{"2", "name2", "mail2"}},
		{customers.Range("4:3"), "'Customers'!3:3", []any{"2", "name2", "mail2"}},
		{customers.Range("A99999999999999999999:C2"), "'Customers'!A2:C2", []any{"1", "name1", "mail1"}},
		{customers.Range("$C$2"), "'Customers'!$C$2", []any{"mail1"}},
		{customers.Range("Customers!B2:C3"), "Customers!B2:C2", []any{"name1", "mail1"}},
		// What isn't a plain range is read whole.
		{sheets.Spreadsheet(book).Range("A2:B3"), "A2:B3", []any{"1", "name1"}},
		{customers.Range("A2:3"), "'Customers'!A2:3", []any{"1", "name1", "mail1"}},
		{customers.Range("A:C3"), "'Customers'!A:C3", []any{"id", "name", "mail"}},
		{customers.Range("2:C"), "'Customers'!2:C", []any{"1", "name1", "mail1"}},
		{customers.Range("A1:B2:C3"), "'Customers'!A1:B2:C3", nil},
		{customers.MajorDimension(sheets.Columns), "'Customers'", []any{"id", "1", "2"}},
		{customers.MajorDimension(sheets.Columns).Range("B1:C3"), "'Customers'!B1:C3", []any{"name", "name1", "name2"}},
		{customers.MajorDimension(sheets.Rows).Range("B1:C3"), "'Customers'!B1:C1", []any{"name", "mail"}},
	} {
		before := len(readRanges(fake))
		got, err := test.client.First(ctx)
		if test.want == nil {
			if err == nil {
				t.Errorf("%s: no error", test.client)
			}
		} else if err != nil {
			t.Errorf("%s: %v", test.client, err)
		} else {
			equal(t, got, test.want)
		}
		if ranges := readRanges(fake)[before:]; len(ranges) != 1 || ranges[0] != test.read {
			t.Errorf("%s: read %v, want %s", test.client, ranges, test.read)
		}
	}

	if _, err := sheets.Spreadsheet(book).First(ctx); !errors.Is(err, sheets.ErrNoRange) {
		t.Errorf("without a sheet: got %v", err)
	}
}
