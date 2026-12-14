// Package keycloak reads users and groups through the Keycloak Admin REST API.
//
// It authenticates with the client-credentials grant. The client's service
// account needs the realm-management roles view-users and query-groups, and
// from Keycloak 26.8 on the client needs the kc-admin-api client scope.
package keycloak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"ksc/internal/auth"
	"ksc/internal/httpx"
	"ksc/internal/model"
)

const pageSize = 100

type Client struct {
	BaseURL      string // e.g. https://sso.example.com (no /admin, no /realms)
	Realm        string
	ClientID     string
	ClientSecret string
	HTTP         *http.Client

	tokens *auth.ClientCredentials // created on first Read, cached across runs
}

// Read loads all users, all groups (including subgroups) and their direct members.
func (c *Client) Read(ctx context.Context) (model.Directory, error) {
	if c.tokens == nil {
		c.tokens = &auth.ClientCredentials{
			TokenURL:     c.base() + "/realms/" + url.PathEscape(c.Realm) + "/protocol/openid-connect/token",
			ClientID:     c.ClientID,
			ClientSecret: c.ClientSecret,
			HTTP:         c.HTTP,
		}
	}
	// Fail early with a clear message if the client credentials are wrong.
	if _, err := c.tokens.Token(ctx); err != nil {
		return model.Directory{}, fmt.Errorf("keycloak token: %w", err)
	}
	r := reader{c: c}

	users, err := r.users(ctx)
	if err != nil {
		return model.Directory{}, fmt.Errorf("keycloak users: %w", err)
	}
	groups, err := r.groups(ctx)
	if err != nil {
		return model.Directory{}, fmt.Errorf("keycloak groups: %w", err)
	}
	return model.Directory{Users: users, Groups: groups}, nil
}

func (c *Client) base() string { return strings.TrimRight(c.BaseURL, "/") }

type reader struct {
	c *Client
}

// errNoAdminScope explains the most likely cause of a 401 from the Admin API.
const errNoAdminScope = "Keycloak rejected the token: since Keycloak 26.8 the client needs the " +
	"kc-admin-api client scope (Clients > ksc > Client scopes > Add client scope > kc-admin-api, as Default)"

func (r reader) get(ctx context.Context, path string, query url.Values, out any) error {
	token, err := r.c.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("keycloak token: %w", err)
	}
	err = httpx.Do(ctx, r.c.HTTP, httpx.Request{
		Method: http.MethodGet,
		URL:    r.c.base() + "/admin/realms/" + url.PathEscape(r.c.Realm) + path + "?" + query.Encode(),
		Bearer: token,
		Out:    out,
	})
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Status == http.StatusUnauthorized {
		return fmt.Errorf("%s: %w", errNoAdminScope, err)
	}
	return err
}

// paged calls fetch with first=0,100,200,… until a short page comes back.
func paged[T any](ctx context.Context, r reader, path string, extra url.Values) ([]T, error) {
	var all []T
	for first := 0; ; first += pageSize {
		q := url.Values{"first": {fmt.Sprint(first)}, "max": {fmt.Sprint(pageSize)}}
		for k, v := range extra {
			q[k] = v
		}
		var page []T
		if err := r.get(ctx, path, q, &page); err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) < pageSize {
			return all, nil
		}
	}
}

type userRep struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Email     string `json:"email"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	Enabled   bool   `json:"enabled"`
}

func (r reader) users(ctx context.Context) ([]model.User, error) {
	reps, err := paged[userRep](ctx, r, "/users", url.Values{"briefRepresentation": {"true"}})
	if err != nil {
		return nil, err
	}
	users := make([]model.User, len(reps))
	for i, u := range reps {
		users[i] = model.User{ID: u.ID, Username: u.Username, Email: u.Email,
			FirstName: u.FirstName, LastName: u.LastName, Enabled: u.Enabled}
	}
	return users, nil
}

type groupRep struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Path          string              `json:"path"`
	Attributes    map[string][]string `json:"attributes"`
	SubGroupCount int                 `json:"subGroupCount"`
	SubGroups     []groupRep          `json:"subGroups"`
}

func (r reader) groups(ctx context.Context) ([]model.Group, error) {
	// briefRepresentation=false: brief groups carry no attributes.
	top, err := paged[groupRep](ctx, r, "/groups", url.Values{"briefRepresentation": {"false"}})
	if err != nil {
		return nil, err
	}
	var out []model.Group
	var walk func(gs []groupRep) error
	walk = func(gs []groupRep) error {
		for _, g := range gs {
			members, err := paged[userRep](ctx, r, "/groups/"+url.PathEscape(g.ID)+"/members",
				url.Values{"briefRepresentation": {"true"}})
			if err != nil {
				return err
			}
			mg := model.Group{ID: g.ID, Name: g.Name, Path: g.Path, Attributes: g.Attributes}
			for _, m := range members {
				mg.Members = append(mg.Members, m.ID)
			}
			out = append(out, mg)

			// Keycloak < 23 returns the whole tree inline; newer versions
			// only report subGroupCount and serve children separately.
			children := g.SubGroups
			if len(children) == 0 && g.SubGroupCount > 0 {
				children, err = paged[groupRep](ctx, r, "/groups/"+url.PathEscape(g.ID)+"/children",
					url.Values{"briefRepresentation": {"false"}})
				if err != nil {
					return err
				}
			}
			if err := walk(children); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(top); err != nil {
		return nil, err
	}
	return out, nil
}
