// Package auth provides the bearer tokens KSC sends: a fixed token, or one
// fetched and refreshed with the OAuth 2.0 client-credentials grant.
package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"ksc/internal/httpx"
)

// TokenSource returns a bearer token that is valid right now.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Static is a fixed token, e.g. an API key.
type Static string

func (s Static) Token(context.Context) (string, error) { return string(s), nil }

// refreshMargin renews a token this long before it expires, so it does not
// run out in the middle of a sync.
const refreshMargin = 30 * time.Second

// ClientCredentials fetches tokens from an OAuth 2.0 token endpoint and
// caches them until shortly before they expire.
type ClientCredentials struct {
	TokenURL     string
	ClientID     string
	ClientSecret string
	Scope        string // optional, space-separated
	HTTP         *http.Client

	mu     sync.Mutex
	token  string
	expiry time.Time
	now    func() time.Time // for tests
}

func (c *ClientCredentials) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now
	if c.now != nil {
		now = c.now
	}
	if c.token != "" && now().Before(c.expiry.Add(-refreshMargin)) {
		return c.token, nil
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
	}
	if c.Scope != "" {
		form.Set("scope", c.Scope)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	err := httpx.Do(ctx, c.HTTP, httpx.Request{
		Method: http.MethodPost, URL: c.TokenURL, Form: []byte(form.Encode()), Out: &out,
	})
	if err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", errors.New("token endpoint returned no access_token")
	}
	c.token = out.AccessToken
	// Without expires_in, use the token for this request only.
	c.expiry = now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return c.token, nil
}
