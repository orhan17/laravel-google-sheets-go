package sheets

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"go.laravel.com/auth/social"
)

// ErrNoToken is the error of a client made with a token that has neither an
// access token nor a refresh token.
var ErrNoToken = errors.New("sheets: the user has no Google token")

// TokenOwner is a user whose Google token the package uses, such as one that
// social login stored:
//
//	func (u User) SheetsToken() social.Token {
//		if u.GoogleToken == nil {
//			return social.Token{}
//		}
//
//		return u.GoogleToken.Value
//	}
type TokenOwner interface {
	SheetsToken() social.Token
}

// For returns a client that acts as user, with the token SheetsToken returns.
func For(user TokenOwner) *Client {
	if user == nil {
		return &Client{err: ErrNoToken}
	}
	if value := reflect.ValueOf(user); value.Kind() == reflect.Pointer && value.IsNil() {
		return &Client{err: ErrNoToken}
	}

	return WithToken(user.SheetsToken())
}

// WithToken returns a client that acts as the user token belongs to. When the
// access token has expired and the token has a refresh token, the client
// refreshes it with GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET, and a token
// with a refresh token but no ExpiresAt is refreshed on first use. Without
// that OAuth client, an expired token with a refresh token is an error
// rather than being sent. A refresh gives up after 10 seconds, whatever the
// request's deadline. Token returns the refreshed token, so you can store
// it.
func WithToken(token social.Token) *Client {
	if token.Access == "" && token.Refresh == "" {
		return &Client{err: ErrNoToken}
	}

	return &Client{user: &user{token: token}}
}

// user is the authentication of a client made with a token. The clients
// chained from it share it, so they share the refreshed token too.
type user struct {
	token social.Token

	mu       sync.Mutex
	source   *recording
	services *services
}

// servicesFor returns the user's services, made with the configuration of the
// application in ctx the first time they are asked for.
func (u *user) servicesFor(ctx context.Context) (*services, *recording, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.services != nil {
		return u.services, u.source, nil
	}

	s := From(ctx)
	s.mu.Lock()
	cfg, tokenURL := s.cfg, s.tokenURL
	s.mu.Unlock()

	token := &oauth2.Token{
		AccessToken:  u.token.Access,
		RefreshToken: u.token.Refresh,
		Expiry:       u.token.ExpiresAt,
		TokenType:    "Bearer",
	}

	var source oauth2.TokenSource
	switch {
	case u.token.Refresh != "" && cfg.ClientID != "" && cfg.ClientSecret != "":
		oauth := &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: string(cfg.ClientSecret),
			Endpoint:     oauth2.Endpoint{TokenURL: tokenURL, AuthStyle: oauth2.AuthStyleInParams},
		}
		// oauth2 never refreshes a token without an expiry, so a token
		// whose age is unknown, such as one converted from the PHP
		// package without its expires_in, is refreshed on first use.
		if token.Expiry.IsZero() {
			token.Expiry = time.Unix(1, 0)
		}
		// The source outlives the request, so it refreshes with its own
		// HTTP client, bounded by a timeout, instead of the request's
		// context.
		source = oauth.TokenSource(context.WithValue(context.Background(), oauth2.HTTPClient, refreshClient()), token)
	case u.token.Access != "":
		source = &static{token: token}
	default:
		return nil, nil, errNoOAuthClient("has only a refresh token")
	}

	recording := &recording{source: source, scopes: u.token.Scopes}
	recording.remember(token)
	made, err := s.userServices(&oauth2.Transport{Source: recording, Base: http.DefaultTransport})
	if err != nil {
		return nil, nil, err
	}
	u.services, u.source = made, recording

	return made, recording, nil
}

// refreshTimeout bounds each refresh of a user's token.
var refreshTimeout = 10 * time.Second

// refreshClient is the HTTP client that refreshes users' tokens. The
// request's deadline doesn't bound a refresh, since the clients chained
// from one token share it, so the client's timeout does.
func refreshClient() *http.Client {
	return &http.Client{Transport: http.DefaultTransport, Timeout: refreshTimeout}
}

func errNoOAuthClient(problem string) error {
	return errors.New("sheets: the user's token " + problem + ": set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET to refresh it")
}

// static is the token source of a token that can't be refreshed. A token
// with a refresh token is one the application meant to refresh, so once it
// has expired, static returns an error instead of sending a stale token.
type static struct {
	token *oauth2.Token
}

func (s *static) Token() (*oauth2.Token, error) {
	if s.token.RefreshToken != "" && !s.token.Expiry.IsZero() && time.Now().After(s.token.Expiry) {
		return nil, errNoOAuthClient("has expired")
	}
	token := *s.token

	return &token, nil
}

// known returns the tokens the user's client has used.
func (u *user) known() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.source == nil {
		return []string{u.token.Access, u.token.Refresh}
	}

	return u.source.known()
}

// recording is a token source that remembers every token it hands out, so
// errors can be cleaned of them.
type recording struct {
	source oauth2.TokenSource
	scopes []string

	mu      sync.Mutex
	secrets []string
}

func (r *recording) Token() (*oauth2.Token, error) {
	token, err := r.source.Token()
	if err != nil {
		return nil, redact(err, r.known()...)
	}
	r.remember(token)

	return token, nil
}

func (r *recording) remember(token *oauth2.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, secret := range []string{token.AccessToken, token.RefreshToken} {
		if secret != "" && !slices.Contains(r.secrets, secret) {
			r.secrets = append(r.secrets, secret)
		}
	}
}

func (r *recording) known() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.secrets)
}

// Token returns the user's current token, refreshed when it had expired, so
// you can store it again. A client made without a token returns ErrNoToken.
func (c *Client) Token(ctx context.Context) (social.Token, error) {
	if err := c.check(); err != nil {
		return social.Token{}, err
	}
	if c.user == nil {
		return social.Token{}, ErrNoToken
	}

	_, source, err := c.user.servicesFor(ctx)
	if err != nil {
		return social.Token{}, err
	}
	token, err := source.Token()
	if err != nil {
		return social.Token{}, err
	}

	return social.Token{
		Access:    token.AccessToken,
		Refresh:   token.RefreshToken,
		ExpiresAt: token.Expiry,
		Scopes:    slices.Clone(source.scopes),
	}, nil
}

// redactedError is an error whose message hides secrets.
type redactedError struct {
	err     error
	secrets []string
}

func (e *redactedError) Error() string {
	message := e.err.Error()
	for _, secret := range e.secrets {
		message = strings.ReplaceAll(message, secret, "[redacted]")
	}

	return message
}

func (e *redactedError) Unwrap() error { return e.err }

// redact hides secrets in err's message.
func redact(err error, secrets ...string) error {
	secrets = slices.DeleteFunc(secrets, func(secret string) bool { return secret == "" })
	if err == nil || len(secrets) == 0 {
		return err
	}

	return &redactedError{err: err, secrets: secrets}
}
