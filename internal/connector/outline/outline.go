// Package outline syncs into Outline (getoutline.com) through its RPC-style
// API, for editions without SCIM.
//
// Outline creates users on their first SSO login, so this connector does not
// create or update users. It manages group membership and suspends users who
// lose access. The API key must belong to an Outline admin (needed to see
// emails and to suspend users).
package outline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"ksc/internal/auth"
	"ksc/internal/connector"
	"ksc/internal/httpx"
	"ksc/internal/model"
)

const pageSize = 100

type Connector struct {
	base   string
	auth   auth.TokenSource
	http   *http.Client
	selfID string // the API key owner; never suspended
}

// New is the connector.Factory for type "outline". It has no options.
func New(s connector.Settings) (connector.Connector, error) {
	var none struct{}
	if err := s.DecodeOptions(&none); err != nil {
		return nil, err
	}
	return &Connector{base: strings.TrimRight(s.URL, "/") + "/api/", auth: s.Auth, http: s.HTTP}, nil
}

func (c *Connector) Capabilities() connector.Capabilities {
	return connector.Capabilities{CreateUsers: false, UpdateUsers: false}
}

func (c *Connector) UserKey(u model.User) string { return u.Email }

func (c *Connector) Profile(u model.User) connector.Profile { return connector.Profile{Email: u.Email} }

func (c *Connector) call(ctx context.Context, method string, body, out any) error {
	token, err := c.auth.Token(ctx)
	if err != nil {
		return fmt.Errorf("outline: get token: %w", err)
	}
	return httpx.Do(ctx, c.http, httpx.Request{
		Method: http.MethodPost, URL: c.base + method, Body: body, Out: out, Bearer: token,
	})
}

type user struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	IsSuspended bool   `json:"isSuspended"`
}

func (c *Connector) ListUsers(ctx context.Context) ([]connector.User, error) {
	var auth struct {
		Data struct {
			User user `json:"user"`
		} `json:"data"`
	}
	if err := c.call(ctx, "auth.info", struct{}{}, &auth); err != nil {
		return nil, fmt.Errorf("outline auth.info: %w", err)
	}
	c.selfID = auth.Data.User.ID

	var out []connector.User
	for offset := 0; ; offset += pageSize {
		var page struct {
			Data []user `json:"data"`
		}
		// "filter": "all" includes suspended users. It is deprecated in favour
		// of "filters" but still supported, and works on older versions too.
		req := map[string]any{"offset": offset, "limit": pageSize, "filter": "all"}
		if err := c.call(ctx, "users.list", req, &page); err != nil {
			return nil, err
		}
		for _, u := range page.Data {
			if u.Email == "" {
				return nil, errors.New("outline users.list returned users without email: the API key must belong to an admin")
			}
			out = append(out, connector.User{ID: u.ID, Key: u.Email, Active: !u.IsSuspended,
				Profile: connector.Profile{Email: u.Email}})
		}
		if len(page.Data) < pageSize {
			return out, nil
		}
	}
}

func (c *Connector) CreateUser(context.Context, model.User) (string, error) {
	return "", fmt.Errorf("outline: users are created on first login: %w", errors.ErrUnsupported)
}

func (c *Connector) UpdateUser(context.Context, string, model.User) error {
	return fmt.Errorf("outline: profiles come from SSO: %w", errors.ErrUnsupported)
}

func (c *Connector) SetUserActive(ctx context.Context, id string, active bool) error {
	if active {
		return c.call(ctx, "users.activate", map[string]string{"id": id}, nil)
	}
	if id == c.selfID {
		return errors.New("refusing to suspend the API key owner (add them to users.ignore)")
	}
	return c.call(ctx, "users.suspend", map[string]string{"id": id}, nil)
}

type group struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *Connector) ListGroups(ctx context.Context) ([]connector.Group, error) {
	var groups []group
	for offset := 0; ; offset += pageSize {
		var page struct {
			Data struct {
				Groups []group `json:"groups"`
			} `json:"data"`
		}
		if err := c.call(ctx, "groups.list", map[string]any{"offset": offset, "limit": pageSize}, &page); err != nil {
			return nil, err
		}
		groups = append(groups, page.Data.Groups...)
		if len(page.Data.Groups) < pageSize {
			break
		}
	}

	out := make([]connector.Group, len(groups))
	for i, g := range groups {
		out[i] = connector.Group{ID: g.ID, Name: g.Name}
		// groups.list only previews memberships; fetch them all.
		for offset := 0; ; offset += pageSize {
			var page struct {
				Data struct {
					Users []user `json:"users"`
				} `json:"data"`
			}
			req := map[string]any{"id": g.ID, "offset": offset, "limit": pageSize}
			if err := c.call(ctx, "groups.memberships", req, &page); err != nil {
				return nil, err
			}
			for _, u := range page.Data.Users {
				out[i].Members = append(out[i].Members, u.ID)
			}
			if len(page.Data.Users) < pageSize {
				break
			}
		}
	}
	return out, nil
}

func (c *Connector) CreateGroup(ctx context.Context, name string) (string, error) {
	var resp struct {
		Data group `json:"data"`
	}
	if err := c.call(ctx, "groups.create", map[string]string{"name": name}, &resp); err != nil {
		return "", err
	}
	if resp.Data.ID == "" {
		return "", fmt.Errorf("outline groups.create %q: response has no id", name)
	}
	return resp.Data.ID, nil
}

func (c *Connector) AddMember(ctx context.Context, groupID, userID string) error {
	return c.call(ctx, "groups.add_user", map[string]string{"id": groupID, "userId": userID}, nil)
}

func (c *Connector) RemoveMember(ctx context.Context, groupID, userID string) error {
	return c.call(ctx, "groups.remove_user", map[string]string{"id": groupID, "userId": userID}, nil)
}
