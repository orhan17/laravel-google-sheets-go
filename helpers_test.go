package sheets_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth/social"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	sheets "github.com/orhan17/laravel-google-sheets-go"
	"github.com/orhan17/laravel-google-sheets-go/sheetstest"
)

// book is the ID of the spreadsheet most tests use.
const book = "book-id"

// User keeps the Google token social login gave them.
type User struct {
	ID          int64                          `json:"id"`
	Name        string                         `json:"name"`
	GoogleToken *crypt.Encrypted[social.Token] `json:"-" db:"google_token"`
	CreatedAt   time.Time                      `json:"created_at"`
	UpdatedAt   time.Time                      `json:"updated_at"`
}

// AuthIdentifier, AuthPassword and AuthRememberToken implement auth.Authenticatable.
func (u User) AuthIdentifier() string { return strconv.FormatInt(u.ID, 10) }
func (u User) AuthPassword() string   { return "" }
func (u User) AuthRememberToken() string {
	return ""
}

func (u User) SheetsToken() social.Token {
	if u.GoogleToken == nil {
		return social.Token{}
	}

	return u.GoogleToken.Value
}

func createUsersTable(ctx context.Context) error {
	return schema.Create(ctx, "users", func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
		table.Text("google_token").Nullable()
		table.Timestamps()
	})
}

// customers answers with the customers sheet's records.
func customers(r *web.Request) *web.Response {
	records, err := sheets.Spreadsheet(book).Sheet("Customers").Records(r)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(records)
}

// addCustomer appends the posted customer to the customers sheet.
func addCustomer(r *web.Request) *web.Response {
	var customer map[string]any
	if err := json.Unmarshal([]byte(r.FormValue("customer")), &customer); err != nil {
		return web.Fail(err)
	}
	if _, err := sheets.Spreadsheet(book).Sheet("Customers").AppendRecords(r, []map[string]any{customer}); err != nil {
		return web.Fail(err)
	}

	return web.Text("added")
}

// mine lists the signed-in user's spreadsheets, and stores their token
// again in case it was refreshed.
func mine(r *web.Request) *web.Response {
	user := r.User[User]()
	client := sheets.For(user)
	list, err := client.SpreadsheetList(r)
	if err != nil {
		return web.Fail(err)
	}

	token, err := client.Token(r)
	if err != nil {
		return web.Fail(err)
	}
	if err := model.Update(r, user, db.Values{"google_token": token}); err != nil {
		return web.Fail(err)
	}

	return web.JSON(list)
}

func newApp(t testing.TB, pkg *sheets.Sheets, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	with = append([]laraveltest.Option{
		laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}),
		laraveltest.RefreshDatabase,
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Packages:   []laravel.Package{pkg},
		Migrations: []db.Migration{{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable}},
		Routes: laravel.Routes{
			Bare: func(route *routing.Router, _ *config.Config) {
				route.Get("/customers", customers)
				route.Post("/customers", addCustomer)
				route.Get("/mine", mine)
			},
		},
	}, with...)
}

// fakeApp is an application whose requests go to a fake with the customers
// spreadsheet.
func fakeApp(t testing.TB, with ...laraveltest.Option) (*laraveltest.Client, *sheetstest.Fake) {
	t.Helper()

	client := newApp(t, sheets.New(), with...)
	fake := sheetstest.New(t, client).AddSpreadsheet(book, "Shop", sheetstest.Sheet{
		Title: "Customers",
		Values: [][]any{
			{"id", "name", "mail"},
			{"1", "name1", "mail1"},
			{"2", "name2", "mail2"},
		},
	}, sheetstest.Sheet{Title: "Orders"})

	return client, fake
}

var rsaKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}

	return key
})

const serviceEmail = "sheets@demo.iam.gserviceaccount.com"

// serviceAccountKey is a service account key whose tokens come from
// tokenURL.
func serviceAccountKey(tokenURL string) string {
	der, err := x509.MarshalPKCS8PrivateKey(rsaKey())
	if err != nil {
		panic(err)
	}
	key, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "demo",
		"private_key_id": "key-1",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   serviceEmail,
		"client_id":      "1234",
		"token_uri":      tokenURL,
	})
	if err != nil {
		panic(err)
	}

	return string(key)
}

// claims decodes a JWT's claims without checking its signature.
func claims(t testing.TB, jwt string) map[string]any {
	t.Helper()

	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("%q isn't a JWT", jwt)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}

	return decoded
}
