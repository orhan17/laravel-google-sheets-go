# Google Sheets for Laravel Go

A port of [revolution/laravel-google-sheets](https://github.com/invokable/laravel-google-sheets) to [Laravel Go](https://laravel.com/go): read and write Google Sheets with a fluent client over the [Sheets API v4](https://pkg.go.dev/google.golang.org/api/sheets/v4), and find spreadsheets through the Drive API.

- Authentication with a service account key (a file or the JSON itself), Application Default Credentials, an API key for public spreadsheets, or a user's OAuth token stored by social login
- Expired user tokens refreshed with `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`, and handed back so you can store them
- Spreadsheets by ID or by title, sheets by title or by ID, ranges in A1 notation
- Rows as `[][]any`, or as records keyed by the header row with `Pluck`, `Where`, `Filter` and `KeyBy`
- Update, append (also from maps matched to the header), clear, and batch updates of values
- Add, rename and delete sheets, and any other spreadsheet request in one batch
- `sheetstest`, an in-memory fake of Sheets, Drive and the token endpoint for your application's tests
- Credentials and tokens never appear in errors, and the configuration's secrets are redacted when printed, logged or encoded as JSON

> **Status:** early release (`v0.x`). The API may change before `v1.0.0`; breaking changes will be listed in the release notes.

## Installation

```shell
go get github.com/orhan17/laravel-google-sheets-go
```

List the package in `bootstrap/app.go`:

```go
import sheets "github.com/orhan17/laravel-google-sheets-go"

Packages: []laravel.Package{sheets.New()},
```

Enable the **Google Sheets API** and the **Google Drive API** in the [Google Cloud console](https://console.cloud.google.com/apis/library). Drive is only needed to list spreadsheets and to find them by title.

### A service account

For background jobs and server-to-server access, create a service account, download its JSON key, and share each spreadsheet with the account's `client_email`. Then point the package at the key, as a path relative to your application's root or as the JSON itself, which suits secrets in CI:

```env
GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION=storage/app/google-service-account.json
```

The application refuses to start when the key can't be read or isn't a service account key (or an `authorized_user` file from gcloud), and the error never quotes the key.

A key loaded in code, such as from a secret manager, works the same way: setting `Credentials` in a function passed to `sheets.New` turns the service account on, unless `GOOGLE_SERVICE_ENABLED` or the function sets `ServiceAccount` itself.

```go
sheets.New(func(cfg *sheets.Config) {
	cfg.Credentials = sheets.Secret(keyFromSecretManager)
})
```

### Application Default Credentials

On Google Cloud, or with `GOOGLE_APPLICATION_CREDENTIALS` or `gcloud auth application-default login`, set no key: the package uses [Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials). They are also what it falls back to when nothing else is configured. If they can't be found, each call returns the error and the next call looks again.

### An API key

To read spreadsheets shared with "Anyone with the link" without signing in, set an API key. It is used only while the service account is off:

```env
GOOGLE_DEVELOPER_KEY=AIza...
```

### Users' own spreadsheets

To act as your users, ask for the Sheets scopes when they log in with Google through [social login](https://laravel.com/go/docs/social-login), with `access_type=offline` so Google issues a refresh token:

```go
func ConnectGoogle(r *web.Request) *web.Response {
	return social.RedirectWith(r, social.Google, social.Options{
		Scopes: []string{
			"https://www.googleapis.com/auth/spreadsheets",
			"https://www.googleapis.com/auth/drive.metadata.readonly",
		},
		Params: url.Values{"access_type": {"offline"}, "prompt": {"consent"}},
	})
}
```

Store `profile.Token` in an encrypted column in your callback, and give your user model a `SheetsToken` method:

```go
type User struct {
	ID          int64                          `json:"id"`
	GoogleToken *crypt.Encrypted[social.Token] `json:"-" db:"google_token"`
	// ...
}

func (u User) SheetsToken() social.Token {
	if u.GoogleToken == nil {
		return social.Token{}
	}

	return u.GoogleToken.Value
}
```

`GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`, which social login reads, are also what the package refreshes expired tokens with. Without them, a token that has a refresh token and has expired is an error that asks for them, rather than a stale token sent to Google. A token with a refresh token but no `ExpiresAt` can't be known to be fresh, so it is refreshed on first use; store it again afterwards, as below, so the next request doesn't refresh it too. A refresh gives up after 10 seconds, whatever the request's deadline, since the clients chained from one token share it.

Tokens stored by the Laravel package (Google's PHP client) hold `created` and `expires_in` instead of an expiry time. Convert them with:

```go
token := social.Token{
	Access:    php.AccessToken,
	Refresh:   php.RefreshToken,
	ExpiresAt: time.Unix(php.Created+php.ExpiresIn, 0),
}
```

## Usage

A spreadsheet's ID is the part of its URL after `/d/`. Given this sheet:

| id | name  | mail  |
|----|-------|-------|
| 1  | name1 | mail1 |
| 2  | name2 | mail2 |

Read it from a handler, a job, or a command, passing the context they receive:

```go
values, err := sheets.Spreadsheet(id).Sheet("Sheet 1").All(r)
// [][]any{{"id", "name", "mail"}, {"1", "name1", "mail1"}, {"2", "name2", "mail2"}}
```

Each selection method returns a changed copy, so you may keep a client and chain from it:

```go
customers := sheets.Spreadsheet(id).Sheet("Customers")

header, err := customers.First(r)
cells, err := customers.Range("A1:B2").All(r)
```

A range without a sheet, such as `A1:B2`, is in the selected sheet. A range with one, such as `Orders!A1`, replaces it. `Sheet` takes a title as it is and always quotes it, so a title that starts with an apostrophe works, and a title can never carry a range of its own: A1 text goes to `Range`.

`First` reads only the first row of the selection, such as `'Customers'!1:1` for a whole sheet or `A3:C3` for `A3:C`, and `AppendRecords` reads the header row the same way, so neither downloads a large sheet. A range it can't narrow, such as a named range, is read whole.

### Records

`Records` keys each row after the first by the header row, as the Laravel package's `collection` method does:

```go
records, err := sheets.Spreadsheet(id).Sheet("Sheet 1").Records(r)
// sheets.Records{{"id": "1", "name": "name1", "mail": "mail1"}, {"id": "2", ...}}

records.Where("name", "name1")       // records whose name is "name1", compared as text
records.Pluck("mail")                // []any{"mail1", "mail2"}
records.KeyBy("id")["2"].String("name") // "name2"
records.Filter(func(r sheets.Record) bool { return r.String("mail") != "" })
```

`Where`, `KeyBy`, `Record.String` and `AppendRecords` compare values as text, so `1` matches `"1"`. Numbers are written in full, so with `UnformattedValue`, which returns numbers as `float64`, the ID `1234567` is `"1234567"` rather than `"1.234567e+06"`.

They encode to JSON as an array of objects, so a handler may return `web.JSON(records)`. To key rows you already have, call `sheets.Combine(header, rows)`.

### Writing

```go
sheet := sheets.Spreadsheet(id).Sheet("Sheet 1")

// Write from A4 on.
sheet.Range("A4").Update(r, [][]any{{"3", "name3", "mail3"}})

// Add rows after the table.
sheet.Append(r, [][]any{{"4", "name4", "mail4"}})

// Add rows from maps, matched to the header row by key.
sheet.AppendRecords(r, []map[string]any{{"name": "name5", "mail": "mail5", "id": 5}})

// Empty a range.
sheet.Range("A2:C3").Clear(r)

// Write several ranges in one call.
sheet.BatchUpdateValues(r,
	&sheetsapi.ValueRange{Range: "A1", Values: [][]any{{"id"}}},
	&sheetsapi.ValueRange{Range: "Totals!B2", Values: [][]any{{"=SUM(Sheet1!A:A)"}}},
)
```

Values are stored as they are (`sheets.Raw`) unless you ask Google to parse them as if a user typed them, which turns `"=SUM(A1:A2)"` into a formula and `"3"` into a number. Appended rows overwrite the empty cells after the table unless you ask for new rows:

```go
sheet.ValueInputOption(sheets.UserEntered).InsertDataOption(sheets.InsertRows).Append(r, rows)
```

### Reading options

```go
sheets.Spreadsheet(id).Sheet("Sheet 1").
	MajorDimension(sheets.Columns).
	ValueRenderOption(sheets.UnformattedValue).
	DateTimeRenderOption(sheets.FormattedString).
	All(r)
```

See [the query parameters](https://developers.google.com/sheets/api/reference/rest/v4/spreadsheets.values/get#query-parameters) for what each does.

### Spreadsheets and sheets

```go
list, err := sheets.SpreadsheetList(r)                 // map[id]name, every page
book, err := sheets.SpreadsheetByTitle(r, "Reports")   // a client of that spreadsheet

titles, err := book.SheetList(r)                       // map[sheetID]title
orders, err := book.SheetByID(r, 1234)                 // selects the sheet with gid 1234

book.AddSheet(r, "2026")
book.RenameSheet(r, "2026", "Archive")
book.DeleteSheet(r, "Archive")

book.SpreadsheetProperties(r)                          // title, locale, time zone...
book.Sheet("Orders").SheetProperties(r)                // sheet ID, grid size...
```

Both search shared drives too, and leave out spreadsheets in the trash, so a trashed copy never wins over the live one.

`BatchUpdate` sends any [spreadsheet requests](https://developers.google.com/sheets/api/reference/rest/v4/spreadsheets/request) in one atomic call, such as formatting:

```go
book.BatchUpdate(r, &sheetsapi.Request{RepeatCell: &sheetsapi.RepeatCellRequest{...}})
```

For anything else, `Service` and `DriveService` return the underlying `*sheets.Service` and `*drive.Service`.

### As a user

`sheets.For(user)` and `sheets.WithToken(token)` return clients that act as a user, with the same methods:

```go
func Spreadsheets(r *web.Request) *web.Response {
	user := r.User[models.User]()
	client := sheets.For(user)

	list, err := client.SpreadsheetList(r)
	if err != nil {
		return web.Fail(err)
	}

	// Store the token again, in case it was refreshed.
	token, err := client.Token(r)
	if err != nil {
		return web.Fail(err)
	}
	if err := model.Update(r, user, db.Values{"google_token": token}); err != nil {
		return web.Fail(err)
	}

	return web.View("sheets.index", list)
}
```

Clients chained from the same `For` or `WithToken` share the token, so it is refreshed once. A user without a token gets `sheets.ErrNoToken`.

### Errors

Google's errors are returned wrapped, so `errors.As(err, &apiErr)` with a `*googleapi.Error` reads their status. The package's own errors are `ErrNoSpreadsheet` and `ErrNoRange` for a missing selection, `ErrSheetNotFound`, `ErrSpreadsheetNotFound`, `ErrNoHeader` for `AppendRecords` on a sheet without one, and `ErrNoToken`.

## Testing

`sheetstest.New` starts a fake Google for one test's application. It keeps spreadsheets in memory, answers the calls this package makes as Google does, refreshes users' tokens, and records every request, so your tests never reach Google:

```go
func TestTheReportListsCustomers(t *testing.T) {
	client := tests.New(t)
	google := sheetstest.New(t, client).AddSpreadsheet("sheet-id", "Shop", sheetstest.Sheet{
		Title:  "Customers",
		Values: [][]any{{"id", "name"}, {"1", "Taylor"}},
	})

	client.Post("/customers", url.Values{"name": {"Abigail"}}).AssertRedirect("/customers")

	if got := google.Values("sheet-id", "Customers"); len(got) != 3 {
		t.Errorf("got %v", got)
	}
	google.AssertSent(func(req sheetstest.Request) bool {
		return strings.HasSuffix(req.Path, ":append")
	})
}
```

- `Fail(status, message)` makes the next call fail as Google does, and `FailRefresh(description)` makes token refreshes fail as when a user revoked access.
- Refreshed tokens are `fake-access-token-1`, `fake-access-token-2`, and so on, and each recorded `Request` has the `Token` it carried.
- `AddFile` adds Drive files that aren't spreadsheets, `Trash` moves a spreadsheet or file to the trash, and `PageSize` splits Drive listings into pages.

The fake models what the package uses: values, sheets, and Drive's `name`, `mimeType` and `trashed` filters. As in Drive, a listing finds trashed files unless its query leaves them out. Other spreadsheet requests, such as formatting, are recorded and answered with an empty reply.

The package's own tests run real Laravel Go applications against the fake, with `go test -race ./...`.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION` | | The service account key: a path relative to the application's root, or the JSON itself. An `authorized_user` file from gcloud works too |
| `GOOGLE_SERVICE_ENABLED` | on when a key is set, here or in code | Authenticate as the service account, with Application Default Credentials when no key is set |
| `GOOGLE_DEVELOPER_KEY` | | An API key for public spreadsheets, used while the service account is off |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | | The OAuth client that refreshes users' tokens, shared with social login |
| `GOOGLE_SHEETS_SCOPES` | `spreadsheets`, `drive.metadata.readonly` | The scopes the service account asks for, separated by commas |
| `GOOGLE_APPLICATION_NAME` | | Sent in the User-Agent |

`sheets.New` takes functions that change the `sheets.Config` read from these variables, such as a user to act as with domain-wide delegation, or client options:

```go
sheets.New(func(cfg *sheets.Config) {
	cfg.Subject = "reports@example.com"
	cfg.Scopes = []string{"https://www.googleapis.com/auth/spreadsheets"}
	cfg.Options = []option.ClientOption{option.WithHTTPClient(proxied)}
})
```

`Subject` needs a service account key: the one in `GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION` or `Credentials`, or, with Application Default Credentials, the one `GOOGLE_APPLICATION_CREDENTIALS` names. The metadata server, gcloud's credentials and `authorized_user` files can't act as another user, so with them a `Subject` is an error (at startup for a key, on the first call for Application Default Credentials) instead of calls quietly made as the service account itself.

`Credentials`, `DeveloperKey` and `ClientSecret` are `sheets.Secret`s: they print as `[redacted]` with `fmt`, in `slog` records, and in JSON, so the config can be logged. Use `string(cfg.DeveloperKey)` for the value.

`Options` apply to both clients, and `SheetsOptions` and `DriveOptions` to one of them. An `option.WithHTTPClient` replaces the credentials of the default client, as it does in Google's libraries. Clients made with `WithToken` or `For` send their requests through their own HTTP client.

## Differences from the Laravel package

- **A client per call chain, not a facade:** `sheets.Spreadsheet(id)` starts a chain, each selection returns a copy, and the calls take the request's context. There is no shared mutable `Sheets` facade, so concurrent requests can't change each other's selection. `setAccessToken` is `WithToken` or `For`, and `getAccessToken` is `Token`.
- **The user trait is an interface:** Go models can't take a trait, so a user model implements `SheetsToken() social.Token` and `sheets.For(user)` replaces `$user->sheets()`.
- **OAuth login is Laravel Go's:** the package doesn't build the Google OAuth flow, so `redirect_uri`, `access_type`, `prompt` and `approval_prompt` belong to `social.RedirectWith`. The package only refreshes tokens.
- **Default scopes:** the Laravel package requires scopes in `config/google.php`. Here they default to the spreadsheets and the Drive metadata that listing needs, and `GOOGLE_SHEETS_SCOPES` changes them.
- **The service account turns itself on:** a key in `GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION` turns it on unless `GOOGLE_SERVICE_ENABLED=false`, and a bad key stops the application at startup instead of failing on the first call. Without a key, Application Default Credentials are used, as in the Laravel package.
- **Records:** `get()` and `collection()` become `All` and `Records` or `Combine`. Cells past the header are left out, where Laravel's `combine` throws on rows longer than the header.
- **AppendRecords keeps falsy values:** the Laravel package writes `''` for `0`, `"0"` and `false` because it checks them with PHP's `empty`. Here only missing keys and `nil` become `""`.
- **Ranges:** sheet titles are always quoted in A1 notation, so titles with spaces, quotes, a leading apostrophe, or that look like cells work. A range with no sheet selected is sent as it is, where the Laravel package sends `!A1`.
- **First and AppendRecords read one row:** the Laravel package downloads the whole range to read the header.
- **Selections are checked:** a call without a spreadsheet, or without a sheet or range, returns `ErrNoSpreadsheet` or `ErrNoRange` before calling Google, and `DeleteSheet` of an unknown title returns `ErrSheetNotFound` instead of sending a null sheet ID.
- **Drive:** `SpreadsheetList` follows every page, where the Laravel package returns the first 100 spreadsheets, and `SpreadsheetByTitle` asks Drive for the title instead of listing everything. Both leave out trashed spreadsheets and include shared drives, which the Laravel package doesn't.
- **Added:** `RenameSheet`, `BatchUpdate`, `BatchUpdateValues`, `ValueInputOption` and `InsertDataOption` as selections, `When` for `Conditionable`, `Subject` for domain-wide delegation, and `sheetstest`.
- **Not ported:**
  - `Macroable`: write functions that take a `*sheets.Client` instead.
  - The magic `__get` and `__call` that reach the Google service: use `Service` and `DriveService`.
  - `setService` and `setDriveService`: use `Options`, `SheetsOptions` and `DriveOptions`, or `sheetstest` in tests.
  - The bundled `Google` facade that makes any Google service: use Google's Go clients with the same credentials.
  - Mockery expectations on the facade (`Sheets::shouldReceive`): use `sheetstest`.

## Contributing

Contributions are welcome, from bug reports to the features of the Laravel package that aren't ported yet. If you use the package and miss something, open an issue or send a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to run the checks.

## License

MIT. See [LICENSE.md](LICENSE.md).
