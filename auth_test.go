package sheets_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/option"

	laravel "go.laravel.com"
	"go.laravel.com/auth/social"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	sheets "github.com/orhan17/laravel-google-sheets-go"
	"github.com/orhan17/laravel-google-sheets-go/sheetstest"
)

// endpoints points the clients at fake without turning off their
// credentials, as Fake does.
func endpoints(fake *sheetstest.Fake) func(cfg *sheets.Config) {
	return func(cfg *sheets.Config) {
		cfg.SheetsOptions = []option.ClientOption{option.WithEndpoint(fake.URL + "/")}
		cfg.DriveOptions = []option.ClientOption{option.WithEndpoint(fake.URL + "/drive/v3/")}
	}
}

func spreadsheetFake(t testing.TB) *sheetstest.Fake {
	t.Helper()

	return sheetstest.NewServer(t).AddSpreadsheet(book, "Shop", sheetstest.Sheet{Title: "Customers", Values: [][]any{{"id"}}})
}

// apiRequests are the requests fake received for the Sheets and Drive
// APIs.
func apiRequests(fake *sheetstest.Fake) []sheetstest.Request {
	return slices.DeleteFunc(fake.Requests(), func(req sheetstest.Request) bool { return req.Path == "/token" })
}

// tokenRequests are the requests fake's token endpoint received.
func tokenRequests(fake *sheetstest.Fake) []sheetstest.Request {
	return slices.DeleteFunc(fake.Requests(), func(req sheetstest.Request) bool { return req.Path != "/token" })
}

// assertServiceAccount checks that the API requests carried the service
// account's token, and returns the claims it signed.
func assertServiceAccount(t *testing.T, fake *sheetstest.Fake) map[string]any {
	t.Helper()

	requests := apiRequests(fake)
	if len(requests) == 0 {
		t.Fatal("no API request was sent")
	}
	token := requests[0].Token
	if token == "fake-service-account-token" {
		grants := tokenRequests(fake)
		if len(grants) == 0 {
			t.Fatal("the token came from nowhere")
		}
		form := string(grants[0].Body)
		start := strings.Index(form, "assertion=")
		if start < 0 {
			t.Fatalf("the token request has no assertion: %s", form)
		}
		token = strings.SplitN(form[start+len("assertion="):], "&", 2)[0]
	}

	got := claims(t, token)
	if got["iss"] != serviceEmail {
		t.Errorf("the token is from %v", got["iss"])
	}

	return got
}

func TestAServiceAccountKeyInTheEnvironmentSignsTheRequests(t *testing.T) {
	fake := spreadsheetFake(t)
	client := newApp(t, sheets.New(endpoints(fake)), laraveltest.Env(map[string]string{
		"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": serviceAccountKey(fake.URL + "/token"),
	}))

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
		t.Fatal(err)
	}

	got := assertServiceAccount(t, fake)
	if scope, _ := got["scope"].(string); !strings.Contains(scope, "auth/spreadsheets") || !strings.Contains(scope, "drive.metadata.readonly") {
		t.Errorf("got scope %q", scope)
	}
	if !sheets.From(client.Context()).Config().ServiceAccount {
		t.Error("a key doesn't turn the service account on")
	}
}

func TestTheSubjectIsDelegatedTo(t *testing.T) {
	fake := spreadsheetFake(t)
	client := newApp(t, sheets.New(endpoints(fake), func(cfg *sheets.Config) {
		cfg.Subject = "admin@example.com"
		cfg.Scopes = []string{"https://www.googleapis.com/auth/spreadsheets.readonly"}
	}), laraveltest.Env(map[string]string{
		"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": serviceAccountKey(fake.URL + "/token"),
	}))

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
		t.Fatal(err)
	}

	got := assertServiceAccount(t, fake)
	if got["sub"] != "admin@example.com" || got["scope"] != "https://www.googleapis.com/auth/spreadsheets.readonly" {
		t.Errorf("got %v", got)
	}
}

func TestAServiceAccountKeyFileIsReadRelativeToTheRoot(t *testing.T) {
	fake := spreadsheetFake(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "google.json"), []byte(serviceAccountKey(fake.URL+"/token")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	for _, path := range []string{"google.json", filepath.Join(dir, "google.json")} {
		client := newApp(t, sheets.New(endpoints(fake)), laraveltest.Env(map[string]string{
			"GOOGLE_SERVICE_ENABLED":               "true",
			"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": path,
		}))
		if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	assertServiceAccount(t, fake)
}

func TestApplicationDefaultCredentialsKeepWorking(t *testing.T) {
	fake := spreadsheetFake(t)
	key := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(key, []byte(serviceAccountKey(fake.URL+"/token")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", key)

	// With the service account on, an API key doesn't replace them.
	for _, env := range []map[string]string{{"GOOGLE_SERVICE_ENABLED": "true", "GOOGLE_DEVELOPER_KEY": "AIza-key"}, {}} {
		client := newApp(t, sheets.New(endpoints(fake)), laraveltest.Env(env))
		if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
			t.Fatalf("%v: %v", env, err)
		}
	}
	assertServiceAccount(t, fake)
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Query.Has("key") })
}

func TestAFailedClientIsMadeAgainNextTime(t *testing.T) {
	fake := spreadsheetFake(t)
	key := filepath.Join(t.TempDir(), "adc.json")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", key)
	client := newApp(t, sheets.New(endpoints(fake)))
	ctx := client.Context()

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(ctx); err == nil {
		t.Fatal("the credentials were found before they existed")
	}

	if err := os.WriteFile(key, []byte(serviceAccountKey(fake.URL+"/token")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(ctx); err != nil {
		t.Fatalf("the first error was kept: %v", err)
	}
}

func TestAnAPIKeyReadsPublicSpreadsheetsAndStaysOutOfErrors(t *testing.T) {
	fake := spreadsheetFake(t)
	client := newApp(t, sheets.New(endpoints(fake)), laraveltest.Env(map[string]string{
		"GOOGLE_DEVELOPER_KEY":    "AIza-secret-key",
		"GOOGLE_APPLICATION_NAME": "Shop Reports",
	}))
	ctx := client.Context()

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(ctx); err != nil {
		t.Fatal(err)
	}
	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Query.Get("key") == "AIza-secret-key" && req.Token == "" && strings.Contains(req.Header.Get("User-Agent"), "Shop Reports")
	})

	fake.Fail(400, "API key AIza-secret-key not valid")
	_, err := sheets.Spreadsheet(book).Sheet("Customers").All(ctx)
	if err == nil || strings.Contains(err.Error(), "AIza-secret-key") || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("got %v", err)
	}
}

func TestTheServiceAccountWinsOverTheAPIKey(t *testing.T) {
	fake := spreadsheetFake(t)
	client := newApp(t, sheets.New(endpoints(fake)), laraveltest.Env(map[string]string{
		"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": serviceAccountKey(fake.URL + "/token"),
		"GOOGLE_DEVELOPER_KEY":                 "AIza-secret-key",
	}))

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
		t.Fatal(err)
	}
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Query.Has("key") })
	assertServiceAccount(t, fake)
}

func TestTheFakeSendsNoCredentials(t *testing.T) {
	client, fake := fakeApp(t, laraveltest.Env(map[string]string{"GOOGLE_DEVELOPER_KEY": "AIza-secret-key"}))

	if _, err := sheets.Spreadsheet(book).Sheet("Customers").All(client.Context()); err != nil {
		t.Fatal(err)
	}
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Query.Has("key") || req.Token != "" })
}

func TestAUsersTokenAuthorizesTheirRequests(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	list, err := sheets.WithToken(social.Token{Access: "user-access"}).SpreadsheetList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, list, map[string]string{book: "Shop"})
	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Path == "/drive/v3/files" && req.Token == "user-access"
	})
}

func TestAnExpiredTokenIsRefreshedOnceAndCanBeStored(t *testing.T) {
	client, fake := fakeApp(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID":     "client-id",
		"GOOGLE_CLIENT_SECRET": "client-secret",
	}))
	ctx := client.Context()
	user := sheets.WithToken(social.Token{
		Access:    "expired-access",
		Refresh:   "user-refresh",
		ExpiresAt: time.Now().Add(-time.Minute),
		Scopes:    []string{"spreadsheets"},
	})

	for _, c := range []*sheets.Client{user.Spreadsheet(book).Sheet("Customers"), user.Spreadsheet(book).Sheet("Orders")} {
		if _, err := c.All(ctx); err != nil {
			t.Fatal(err)
		}
	}

	grants := tokenRequests(fake)
	if len(grants) != 1 {
		t.Fatalf("refreshed %d times", len(grants))
	}
	form := string(grants[0].Body)
	for _, want := range []string{"grant_type=refresh_token", "refresh_token=user-refresh", "client_id=client-id", "client_secret=client-secret"} {
		if !strings.Contains(form, want) {
			t.Errorf("the refresh lacks %s: %s", want, form)
		}
	}
	fake.AssertNotSent(func(req sheetstest.Request) bool { return req.Token == "expired-access" })

	token, err := user.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if token.Access != "fake-access-token-1" || token.Refresh != "user-refresh" || !token.ExpiresAt.After(time.Now()) || !slices.Equal(token.Scopes, []string{"spreadsheets"}) {
		t.Errorf("got %v", token)
	}
}

func TestAValidTokenIsntRefreshed(t *testing.T) {
	client, fake := fakeApp(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID":     "client-id",
		"GOOGLE_CLIENT_SECRET": "client-secret",
	}))

	token := social.Token{Access: "fresh", Refresh: "user-refresh", ExpiresAt: time.Now().Add(time.Hour)}
	got, err := sheets.WithToken(token).Token(client.Context())
	if err != nil || got.Access != "fresh" {
		t.Errorf("got %v, %v", got, err)
	}
	if len(tokenRequests(fake)) != 0 {
		t.Error("a valid token was refreshed")
	}
}

func TestARefreshTokenAloneNeedsTheOAuthClient(t *testing.T) {
	client, _ := fakeApp(t)

	_, err := sheets.WithToken(social.Token{Refresh: "user-refresh"}).Spreadsheet(book).Sheet("Customers").All(client.Context())
	if err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") || strings.Contains(err.Error(), "user-refresh") {
		t.Errorf("got %v", err)
	}
}

func TestARefreshNeedsTheClientSecretToo(t *testing.T) {
	noSecret := newApp(t, sheets.New(func(cfg *sheets.Config) { cfg.ClientID, cfg.ClientSecret = "client-id", "" }))
	sheetstest.New(t, noSecret)
	_, err := sheets.WithToken(social.Token{Refresh: "user-refresh"}).Token(noSecret.Context())
	if err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_SECRET") {
		t.Errorf("got %v", err)
	}
}

func TestTokensStayOutOfErrors(t *testing.T) {
	client, fake := fakeApp(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID":     "client-id",
		"GOOGLE_CLIENT_SECRET": "client-secret",
	}))
	ctx := client.Context()

	fake.FailRefresh("the refresh token rt-secret and at-secret were revoked")
	expired := sheets.WithToken(social.Token{Access: "at-secret", Refresh: "rt-secret", ExpiresAt: time.Now().Add(-time.Minute)})
	_, err := expired.Spreadsheet(book).Sheet("Customers").All(ctx)
	if err == nil || strings.Contains(err.Error(), "rt-secret") || strings.Contains(err.Error(), "at-secret") || !strings.Contains(err.Error(), "revoked") {
		t.Errorf("All: got %v", err)
	}
	if _, err := expired.Token(ctx); err == nil || strings.Contains(err.Error(), "rt-secret") {
		t.Errorf("Token: got %v", err)
	}

	fake.Fail(401, "at-secret has expired")
	_, err = sheets.WithToken(social.Token{Access: "at-secret"}).Spreadsheet(book).Sheet("Customers").All(ctx)
	if err == nil || strings.Contains(err.Error(), "at-secret") {
		t.Errorf("got %v", err)
	}

	fake.Fail(401, "at-secret has expired")
	_, err = sheets.WithToken(social.Token{Access: "at-secret"}).SpreadsheetList(ctx)
	if err == nil || strings.Contains(err.Error(), "at-secret") {
		t.Errorf("Drive: got %v", err)
	}
}

func TestAClientNeedsAToken(t *testing.T) {
	client, fake := fakeApp(t)
	ctx := client.Context()

	var nobody *User
	for name, c := range map[string]*sheets.Client{
		"empty token":   sheets.WithToken(social.Token{}),
		"nil user":      sheets.For(nil),
		"user without":  sheets.For(User{}),
		"typed nil":     sheets.For(nobody),
		"default token": sheets.Spreadsheet(book),
	} {
		if _, err := c.Token(ctx); !errors.Is(err, sheets.ErrNoToken) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, err := sheets.For(User{}).SpreadsheetList(ctx); !errors.Is(err, sheets.ErrNoToken) {
		t.Errorf("got %v", err)
	}
	if len(fake.Requests()) != 0 {
		t.Error("a client without a token sent requests")
	}
}

func TestASignedInUsersTokenIsUsedAndStoredAgain(t *testing.T) {
	client, fake := fakeApp(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID":     "client-id",
		"GOOGLE_CLIENT_SECRET": "client-secret",
	}))
	ctx := client.Context()
	user := User{Name: "Taylor", GoogleToken: new(crypt.NewEncrypted(social.Token{
		Access:    "expired-access",
		Refresh:   "user-refresh",
		ExpiresAt: time.Now().Add(-time.Minute),
	}))}
	if err := model.Create(ctx, &user); err != nil {
		t.Fatal(err)
	}

	client.ActingAs(&user).Get("/mine").AssertOK().AssertExactJSON(map[string]string{book: "Shop"})

	fake.AssertSent(func(req sheetstest.Request) bool {
		return req.Path == "/drive/v3/files" && req.Token == "fake-access-token-1"
	})
	stored, err := model.Find[User](ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.SheetsToken(); got.Access != "fake-access-token-1" || got.Refresh != "user-refresh" {
		t.Errorf("stored %v", got)
	}
}

func TestPrintingHidesSecrets(t *testing.T) {
	cfg := sheets.Config{Credentials: `{"private_key": "pk"}`, DeveloperKey: "AIza-key", ClientID: "id", ClientSecret: "client-secret"}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		printed := fmt.Sprintf(format, cfg)
		if strings.Contains(printed, "pk") || strings.Contains(printed, "AIza-key") || strings.Contains(printed, "client-secret") || !strings.Contains(printed, "id") {
			t.Errorf("%s: %s", format, printed)
		}
	}
	if printed := fmt.Sprint(sheets.Config{}); strings.Contains(printed, "[redacted]") {
		t.Errorf("empty secrets look set: %s", printed)
	}

	client := sheets.WithToken(social.Token{Access: "at-secret", Refresh: "rt-secret"}).Spreadsheet(book).Sheet("Customers")
	for _, format := range []string{"%v", "%+v", "%s"} {
		if printed := fmt.Sprintf(format, client); strings.Contains(printed, "secret") || !strings.Contains(printed, book) {
			t.Errorf("%s: %s", format, printed)
		}
	}
}

func startupError(t *testing.T, env map[string]string) error {
	t.Helper()

	_, err := laravel.New(laravel.Options{
		Config:   laraveltest.Config(),
		Env:      config.NewEnv(env),
		Packages: []laravel.Package{sheets.New()},
	})

	return err
}

func TestBadCredentialsStopTheApplication(t *testing.T) {
	key := serviceAccountKey("https://oauth2.googleapis.com/token")
	with := func(field, value string) string {
		var fields map[string]string
		if err := json.Unmarshal([]byte(key), &fields); err != nil {
			t.Fatal(err)
		}
		fields[field] = value
		changed, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}

		return string(changed)
	}

	for name, test := range map[string]struct {
		credentials string
		want        string
	}{
		"not JSON":        {`{"type": "service_account", oops`, "isn't a JSON credentials file"},
		"external":        {`{"type": "external_account", "credential_source": {"url": "http://169.254.169.254"}}`, `"external_account"`},
		"no type":         {`{"project_id": "x"}`, `""`},
		"no email":        {with("client_email", ""), "no client_email"},
		"bad private key": {with("private_key", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"), "isn't a PEM private key"},
		"not PEM":         {with("private_key", "secret-not-pem"), "isn't a PEM private key"},
		"missing file":    {"secret-value-that-is-no-path", "can't be read"},
	} {
		err := startupError(t, map[string]string{"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": test.credentials})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v", name, err)
			continue
		}
		for _, secret := range []string{"secret", "PRIVATE KEY", "oops"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error shows %q: %v", name, secret, err)
			}
		}
	}
}

func TestADisabledServiceAccountIgnoresItsKey(t *testing.T) {
	err := startupError(t, map[string]string{
		"GOOGLE_SERVICE_ENABLED":               "false",
		"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": "not even JSON",
	})
	if err != nil {
		t.Errorf("got %v", err)
	}
}

func TestAnAuthorizedUserFileIsAccepted(t *testing.T) {
	client := newApp(t, sheets.New(), laraveltest.Env(map[string]string{
		"GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION": `{"type": "authorized_user", "client_id": "id", "client_secret": "secret", "refresh_token": "refresh"}`,
	}))
	if !sheets.From(client.Context()).Config().ServiceAccount {
		t.Error("the service account is off")
	}
}

func TestTheEnvironmentFillsTheConfig(t *testing.T) {
	client := newApp(t, sheets.New(), laraveltest.Env(map[string]string{
		"GOOGLE_SHEETS_SCOPES":    "a, b",
		"GOOGLE_APPLICATION_NAME": "Shop",
		"GOOGLE_DEVELOPER_KEY":    "key",
		"GOOGLE_CLIENT_ID":        "id",
		"GOOGLE_CLIENT_SECRET":    "secret",
	}))

	cfg := sheets.From(client.Context()).Config()
	if !slices.Equal(cfg.Scopes, []string{"a", "b"}) || cfg.ApplicationName != "Shop" || cfg.DeveloperKey != "key" ||
		cfg.ClientID != "id" || cfg.ClientSecret != "secret" || cfg.ServiceAccount {
		t.Errorf("got %+v", cfg)
	}

	cfg = sheets.From(newApp(t, sheets.New()).Context()).Config()
	if !slices.Equal(cfg.Scopes, sheets.DefaultScopes) || cfg.ClientID != "" || cfg.ServiceAccount {
		t.Errorf("defaults: got %+v", cfg)
	}
}
