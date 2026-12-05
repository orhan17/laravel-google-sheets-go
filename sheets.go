// Package sheets reads and writes Google Sheets from Laravel Go
// applications. It is a port of revolution/laravel-google-sheets: a fluent
// client over the Sheets API v4 that authenticates with a service account,
// Application Default Credentials, an API key, or a user's OAuth token, and
// lists spreadsheets through the Drive API.
package sheets

import (
	"context"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"golang.org/x/oauth2/google"
	drive "google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
	sheetsapi "google.golang.org/api/sheets/v4"

	laravel "go.laravel.com"
	"go.laravel.com/config"
)

// DefaultScopes are the OAuth scopes the service account and Application
// Default Credentials ask for: the spreadsheets, and the Drive metadata that
// listing and finding spreadsheets by title read.
var DefaultScopes = []string{sheetsapi.SpreadsheetsScope, drive.DriveMetadataReadonlyScope}

// Config is the package's configuration. Register fills it from the
// environment, then applies the functions passed to [New].
type Config struct {
	// ServiceAccount makes the default client authenticate as a service
	// account: with Credentials when they are set, otherwise with
	// Application Default Credentials. GOOGLE_SERVICE_ENABLED sets it.
	// Unless that variable or a configure function sets it, it is on when
	// Credentials are set, by the environment or by a configure function.
	ServiceAccount bool
	// Credentials are a service account key, or an authorized_user file
	// from gcloud: the path of the JSON file, relative to the application's
	// root, or the JSON itself. GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION sets
	// them.
	Credentials Secret
	// Subject is the user a service account acts as, with domain-wide
	// delegation. Only a service account key can act as a user: in
	// Credentials, or, with Application Default Credentials, in the file
	// GOOGLE_APPLICATION_CREDENTIALS names. With any other credentials,
	// such as an authorized_user file or the metadata server, a Subject is
	// an error rather than being ignored.
	Subject string
	// DeveloperKey is an API key for public spreadsheets. The default
	// client uses it when the service account is off. GOOGLE_DEVELOPER_KEY
	// sets it.
	DeveloperKey Secret
	// ClientID and ClientSecret are the OAuth client that refreshes users'
	// expired tokens. GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET set them, as
	// they do for social login.
	ClientID     string
	ClientSecret Secret
	// Scopes are what the service account and Application Default
	// Credentials ask for. GOOGLE_SHEETS_SCOPES sets them, separated by
	// commas, and they default to DefaultScopes.
	Scopes []string
	// ApplicationName is sent as the User-Agent. GOOGLE_APPLICATION_NAME
	// sets it.
	ApplicationName string
	// Options are more client options for both the Sheets and the Drive
	// client, such as an HTTP client with a proxy for the default client.
	Options []option.ClientOption
	// SheetsOptions and DriveOptions are client options for one of the two,
	// such as option.WithEndpoint.
	SheetsOptions []option.ClientOption
	DriveOptions  []option.ClientOption
}

// String formats c with its secrets redacted.
func (c Config) String() string {
	return fmt.Sprintf("{ServiceAccount:%t Credentials:%s Subject:%s DeveloperKey:%s ClientID:%s ClientSecret:%s Scopes:%v ApplicationName:%s}",
		c.ServiceAccount, c.Credentials.quoted(), c.Subject, c.DeveloperKey.quoted(), c.ClientID, c.ClientSecret.quoted(), c.Scopes, c.ApplicationName)
}

// GoString formats c for %#v with its secrets redacted.
func (c Config) GoString() string {
	return "sheets.Config" + c.String()
}

// Secret is a credential, such as a key or a client secret. It prints as
// "[redacted]" with fmt, in slog records and when encoded as JSON or text,
// so a Config can be logged without leaking it. Convert it with string(s)
// to use the value.
type Secret string

// String returns "[redacted]" for a set secret and "" for an empty one.
func (s Secret) String() string {
	if s == "" {
		return ""
	}

	return "[redacted]"
}

// GoString keeps %#v from printing the secret.
func (s Secret) GoString() string { return `sheets.Secret("` + s.String() + `")` }

// LogValue keeps slog from printing the secret.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText keeps JSON and other encoders from writing the secret.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// quoted is the secret as Config.String shows it.
func (s Secret) quoted() string {
	if s == "" {
		return `""`
	}

	return s.String()
}

// Sheets is the package. Install it with laravel.Options.Packages.
type Sheets struct {
	configure []func(cfg *Config)

	mu    sync.Mutex
	cfg   Config
	creds *auth.Credentials
	// fake is the URL of a fake server that every request goes to.
	fake     string
	tokenURL string
	// services are the default client's services, made on first use.
	services *services
}

// services are the Sheets and Drive services of one way of authenticating.
type services struct {
	sheets *sheetsapi.Service
	drive  *drive.Service
}

// New returns the package. Each configure function changes the settings that
// Register read from the environment.
func New(configure ...func(cfg *Config)) *Sheets {
	return &Sheets{configure: configure}
}

// Register reads the configuration, checks the service account key, and
// registers the package's service.
func (s *Sheets) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		Credentials:     Secret(env.String("GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION", "")),
		DeveloperKey:    Secret(env.String("GOOGLE_DEVELOPER_KEY", "")),
		Scopes:          env.List("GOOGLE_SHEETS_SCOPES"),
		ApplicationName: env.String("GOOGLE_APPLICATION_NAME", ""),
	}
	_, switched := env.Lookup("GOOGLE_SERVICE_ENABLED")
	cfg.ServiceAccount = env.Bool("GOOGLE_SERVICE_ENABLED", cfg.Credentials != "")
	if google := app.Config().Social.Google; google != nil {
		cfg.ClientID, cfg.ClientSecret = google.ClientID, Secret(google.ClientSecret)
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = slices.Clone(DefaultScopes)
	}
	enabled := cfg.ServiceAccount
	for _, change := range s.configure {
		change(&cfg)
	}
	// Unless the environment or a configure function chose, credentials
	// set in code turn the service account on, as a key in the
	// environment does.
	if !switched && cfg.ServiceAccount == enabled {
		cfg.ServiceAccount = cfg.Credentials != ""
	}

	var creds *auth.Credentials
	if cfg.ServiceAccount && cfg.Credentials != "" {
		var err error
		if creds, err = serviceCredentials(cfg, config.Root()); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.cfg, s.creds, s.services, s.fake = cfg, creds, nil, ""
	s.tokenURL = google.Endpoint.TokenURL
	s.mu.Unlock()

	app.Services(s)

	return nil
}

// From returns the Sheets that ctx's application installed. It panics when
// the application didn't list the package.
func From(ctx context.Context) *Sheets {
	return laravel.ServicesOf[*Sheets](ctx)
}

// Config returns the configuration the package registered with.
func (s *Sheets) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.cfg
}

// Fake sends every request, token refreshes included, to the server at url
// instead of Google, and the default client sends no credentials. The
// sheetstest package calls it, so tests rarely need to.
func (s *Sheets) Fake(url string) {
	url = strings.TrimRight(url, "/")

	s.mu.Lock()
	defer s.mu.Unlock()
	s.fake, s.tokenURL, s.services = url, url+"/token", nil
}

// defaults returns the default client's services, made the first time they
// are asked for. An error isn't kept, so the next call tries again, such as
// after the metadata server comes up.
func (s *Sheets) defaults() (*services, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.services != nil {
		return s.services, nil
	}

	var auth []option.ClientOption
	switch {
	case s.fake != "":
		auth = []option.ClientOption{option.WithoutAuthentication()}
	case s.creds != nil:
		auth = []option.ClientOption{option.WithAuthCredentials(s.creds)}
	case !s.cfg.ServiceAccount && s.cfg.DeveloperKey != "":
		auth = []option.ClientOption{option.WithAPIKey(string(s.cfg.DeveloperKey))}
	case s.cfg.Subject != "":
		// Only a service account key can act as the subject, so it must be
		// the file GOOGLE_APPLICATION_CREDENTIALS names.
		creds, err := delegatedCredentials(s.cfg)
		if err != nil {
			return nil, err
		}
		auth = []option.ClientOption{option.WithAuthCredentials(creds)}
	default:
		// Application Default Credentials: GOOGLE_APPLICATION_CREDENTIALS,
		// gcloud's credentials, or the metadata server.
		auth = []option.ClientOption{option.WithScopes(s.cfg.Scopes...)}
	}

	made, err := s.make(auth)
	if err != nil {
		return nil, redact(err, string(s.cfg.DeveloperKey))
	}
	s.services = made

	return made, nil
}

// make creates the services with auth's options. They outlive the request
// that first needs them, so they are made without its context.
func (s *Sheets) make(auth []option.ClientOption) (*services, error) {
	common := append(append([]option.ClientOption{}, s.cfg.Options...), auth...)

	sheetsOptions := append(append(append([]option.ClientOption{}, common...), s.cfg.SheetsOptions...), s.endpoint("/")...)
	sheetsService, err := sheetsapi.NewService(context.Background(), sheetsOptions...)
	if err != nil {
		return nil, fmt.Errorf("sheets: the Sheets client can't be made: %w", err)
	}

	driveOptions := append(append(append([]option.ClientOption{}, common...), s.cfg.DriveOptions...), s.endpoint("/drive/v3/")...)
	driveService, err := drive.NewService(context.Background(), driveOptions...)
	if err != nil {
		return nil, fmt.Errorf("sheets: the Drive client can't be made: %w", err)
	}

	if s.cfg.ApplicationName != "" {
		sheetsService.UserAgent = s.cfg.ApplicationName
		driveService.UserAgent = s.cfg.ApplicationName
	}

	return &services{sheets: sheetsService, drive: driveService}, nil
}

// endpoint points a client at the fake server, under path.
func (s *Sheets) endpoint(path string) []option.ClientOption {
	if s.fake == "" {
		return nil
	}

	return []option.ClientOption{option.WithEndpoint(s.fake + path)}
}

// userServices makes services that authorize with transport.
func (s *Sheets) userServices(transport http.RoundTripper) (*services, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.make([]option.ClientOption{option.WithHTTPClient(&http.Client{Transport: transport})})
}

// keyTypes are the kinds of credentials files Credentials may hold. Others,
// such as external accounts, work through Application Default Credentials.
var keyTypes = map[string]credentials.CredType{
	"service_account": credentials.ServiceAccount,
	"authorized_user": credentials.AuthorizedUser,
}

// serviceCredentials reads and checks the key that cfg.Credentials holds or
// names. Its errors never quote the key.
func serviceCredentials(cfg Config, root string) (*auth.Credentials, error) {
	key, err := readKey(string(cfg.Credentials), root)
	if err != nil {
		return nil, err
	}

	return credentialsFrom(key, cfg, "GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION")
}

// delegatedCredentials are the Application Default Credentials that act as
// cfg.Subject: the service account key GOOGLE_APPLICATION_CREDENTIALS names.
// The metadata server, gcloud's credentials and other kinds of files would
// ignore the subject and act as themselves, so they are an error.
func delegatedCredentials(cfg Config) (*auth.Credentials, error) {
	path := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	if path == "" {
		return nil, errors.New("sheets: a Subject needs a service account key: set GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION, or GOOGLE_APPLICATION_CREDENTIALS to the key's path, since the metadata server and gcloud's credentials can't act as another user")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sheets: a Subject needs a service account key, but the file GOOGLE_APPLICATION_CREDENTIALS names can't be read: %w", err)
	}

	return credentialsFrom(key, cfg, "GOOGLE_APPLICATION_CREDENTIALS")
}

// credentialsFrom checks key, which the variable name holds or names, and
// makes credentials of it. Its errors never quote the key.
func credentialsFrom(key []byte, cfg Config, name string) (*auth.Credentials, error) {
	var file struct {
		Type        string `json:"type"`
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
	}
	if err := json.Unmarshal(key, &file); err != nil {
		return nil, fmt.Errorf("sheets: %s isn't a JSON credentials file", name)
	}
	if cfg.Subject != "" && file.Type != string(credentials.ServiceAccount) {
		return nil, fmt.Errorf("sheets: a Subject needs a service account key, but %s holds a %q, which can't act as another user", name, file.Type)
	}
	credType, ok := keyTypes[file.Type]
	if !ok {
		return nil, fmt.Errorf("sheets: the credentials are a %q, but they must be a service_account or authorized_user file: use GOOGLE_APPLICATION_CREDENTIALS for other kinds", file.Type)
	}
	if credType == credentials.ServiceAccount {
		if file.ClientEmail == "" {
			return nil, errors.New("sheets: the service account key has no client_email")
		}
		if !validPrivateKey(file.PrivateKey) {
			return nil, errors.New("sheets: the service account key's private_key isn't a PEM private key")
		}
	}

	creds, err := credentials.NewCredentialsFromJSON(credType, key, &credentials.DetectOptions{
		Scopes:  cfg.Scopes,
		Subject: cfg.Subject,
	})
	if err != nil {
		return nil, fmt.Errorf("sheets: the credentials can't be used: %w", err)
	}

	return creds, nil
}

// readKey returns the JSON that credentials hold, or read from the file they
// name.
func readKey(credentials, root string) ([]byte, error) {
	credentials = strings.TrimSpace(credentials)
	if strings.HasPrefix(credentials, "{") {
		return []byte(credentials), nil
	}

	path := credentials
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}

	key, err := os.ReadFile(path)
	if err != nil {
		// The error would repeat the value, which may be a secret in
		// the wrong format rather than a path.
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}

		return nil, fmt.Errorf("sheets: the file GOOGLE_SERVICE_ACCOUNT_JSON_LOCATION names can't be read: %w", err)
	}

	return key, nil
}

func validPrivateKey(key string) bool {
	block, _ := pem.Decode([]byte(key))
	if block == nil {
		return false
	}
	if _, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		return true
	}
	_, err := x509.ParsePKCS1PrivateKey(block.Bytes)

	return err == nil
}

var _ laravel.Package = (*Sheets)(nil)
