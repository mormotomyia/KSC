// Package scim is the default connector: a SCIM 2.0 client (RFC 7643/7644).
//
// Target quirks are switched on through options instead of new code where
// possible.
package scim

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"ksc/internal/auth"
	"ksc/internal/connector"
	"ksc/internal/httpx"
	"ksc/internal/model"
)

const (
	schemaUser    = "urn:ietf:params:scim:schemas:core:2.0:User"
	schemaGroup   = "urn:ietf:params:scim:schemas:core:2.0:Group"
	schemaPatchOp = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	pageSize      = 100
)

// Options are set under `options:` of a scim target.
type Options struct {
	// UserName is the Keycloak field sent as SCIM userName (the match key):
	// "email" (default) or "username".
	UserName string `yaml:"userName"`
	// Deactivate is how a user is deactivated: "suspend" (default, PATCH
	// active=false) or "delete" (DELETE /Users/{id}).
	Deactivate string `yaml:"deactivate"`
	// UserUpdate is how profile changes are written: "put" (default) or "patch".
	UserUpdate string `yaml:"userUpdate"`
}

type Connector struct {
	base string
	auth auth.TokenSource
	http *http.Client
	opt  Options
}

// New is the connector.Factory for type "scim".
func New(s connector.Settings) (connector.Connector, error) {
	opt := Options{UserName: "email", Deactivate: "suspend", UserUpdate: "put"}
	if err := s.DecodeOptions(&opt); err != nil {
		return nil, err
	}
	if opt.UserName != "email" && opt.UserName != "username" {
		return nil, fmt.Errorf("scim: options.userName must be email or username, got %q", opt.UserName)
	}
	if opt.Deactivate != "suspend" && opt.Deactivate != "delete" {
		return nil, fmt.Errorf("scim: options.deactivate must be suspend or delete, got %q", opt.Deactivate)
	}
	if opt.UserUpdate != "put" && opt.UserUpdate != "patch" {
		return nil, fmt.Errorf("scim: options.userUpdate must be put or patch, got %q", opt.UserUpdate)
	}
	return &Connector{base: strings.TrimRight(s.URL, "/"), auth: s.Auth, http: s.HTTP, opt: opt}, nil
}

func (c *Connector) Capabilities() connector.Capabilities {
	return connector.Capabilities{CreateUsers: true, UpdateUsers: true}
}

func (c *Connector) UserKey(u model.User) string {
	if c.opt.UserName == "username" {
		return u.Username
	}
	return u.Email
}

func (c *Connector) Profile(u model.User) connector.Profile {
	return connector.Profile{UserName: c.UserKey(u), Email: u.Email, GivenName: u.FirstName, FamilyName: u.LastName}
}

// --- wire types -------------------------------------------------------------

type name struct {
	GivenName  string `json:"givenName,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
}

type email struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

type user struct {
	Schemas     []string `json:"schemas,omitempty"`
	ID          string   `json:"id,omitempty"`
	ExternalID  string   `json:"externalId,omitempty"`
	UserName    string   `json:"userName"`
	Name        *name    `json:"name,omitempty"`
	DisplayName string   `json:"displayName,omitempty"`
	Emails      []email  `json:"emails,omitempty"`
	Active      *bool    `json:"active,omitempty"`
}

type member struct {
	Value string `json:"value"`
}

type group struct {
	Schemas     []string `json:"schemas,omitempty"`
	ID          string   `json:"id,omitempty"`
	DisplayName string   `json:"displayName"`
	Members     []member `json:"members,omitempty"`
}

type listResponse[T any] struct {
	TotalResults int `json:"totalResults"`
	Resources    []T `json:"Resources"`
}

type patchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path,omitempty"`
	Value any    `json:"value,omitempty"`
}

type patch struct {
	Schemas    []string  `json:"schemas"`
	Operations []patchOp `json:"Operations"`
}

func newPatch(ops ...patchOp) patch { return patch{Schemas: []string{schemaPatchOp}, Operations: ops} }

func (c *Connector) do(ctx context.Context, method, path string, body, out any) error {
	token, err := c.auth.Token(ctx)
	if err != nil {
		return fmt.Errorf("scim: get token: %w", err)
	}
	return httpx.Do(ctx, c.http, httpx.Request{
		Method: method, URL: c.base + path, Body: body, Out: out,
		Bearer: token, ContentType: "application/scim+json",
	})
}

// list pages through a resource type. extra is added to every page request.
func list[T any](ctx context.Context, c *Connector, path string, extra url.Values) ([]T, error) {
	var all []T
	for start := 1; ; {
		var page listResponse[T]
		q := url.Values{"startIndex": {fmt.Sprint(start)}, "count": {fmt.Sprint(pageSize)}}
		for k, v := range extra {
			q[k] = v
		}
		if err := c.do(ctx, http.MethodGet, path+"?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Resources...)
		start += len(page.Resources)
		if len(page.Resources) == 0 || len(all) >= page.TotalResults {
			return all, nil
		}
	}
}

func (c *Connector) toSCIM(u model.User) user {
	active := u.Enabled
	su := user{
		Schemas:     []string{schemaUser},
		ExternalID:  u.ID,
		UserName:    c.UserKey(u),
		Name:        &name{GivenName: u.FirstName, FamilyName: u.LastName},
		DisplayName: u.DisplayName(),
		Active:      &active,
	}
	if u.Email != "" {
		su.Emails = []email{{Value: u.Email, Type: "work", Primary: true}}
	}
	return su
}

// --- users ------------------------------------------------------------------

func (c *Connector) ListUsers(ctx context.Context) ([]connector.User, error) {
	users, err := list[user](ctx, c, "/Users", nil)
	if err != nil {
		return nil, err
	}
	out := make([]connector.User, len(users))
	for i, u := range users {
		p := connector.Profile{UserName: u.UserName}
		if u.Name != nil {
			p.GivenName, p.FamilyName = u.Name.GivenName, u.Name.FamilyName
		}
		for j, e := range u.Emails {
			if e.Primary || j == 0 {
				p.Email = e.Value
			}
		}
		out[i] = connector.User{
			ID:      u.ID,
			Key:     u.UserName,
			Active:  u.Active == nil || *u.Active, // absent means active
			Profile: p,
		}
	}
	return out, nil
}

func (c *Connector) CreateUser(ctx context.Context, u model.User) (string, error) {
	var created user
	if err := c.do(ctx, http.MethodPost, "/Users", c.toSCIM(u), &created); err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", fmt.Errorf("scim: create user %s: response has no id", c.UserKey(u))
	}
	return created.ID, nil
}

func (c *Connector) UpdateUser(ctx context.Context, id string, u model.User) error {
	su := c.toSCIM(u)
	if c.opt.UserUpdate == "patch" {
		return c.do(ctx, http.MethodPatch, "/Users/"+url.PathEscape(id), newPatch(
			patchOp{Op: "replace", Path: "userName", Value: su.UserName},
			patchOp{Op: "replace", Path: "name.givenName", Value: u.FirstName},
			patchOp{Op: "replace", Path: "name.familyName", Value: u.LastName},
			patchOp{Op: "replace", Path: "displayName", Value: su.DisplayName},
			patchOp{Op: "replace", Path: "emails", Value: su.Emails},
		), nil)
	}
	su.ID = id
	return c.do(ctx, http.MethodPut, "/Users/"+url.PathEscape(id), su, nil)
}

func (c *Connector) SetUserActive(ctx context.Context, id string, active bool) error {
	if !active && c.opt.Deactivate == "delete" {
		return c.do(ctx, http.MethodDelete, "/Users/"+url.PathEscape(id), nil, nil)
	}
	return c.do(ctx, http.MethodPatch, "/Users/"+url.PathEscape(id),
		newPatch(patchOp{Op: "replace", Path: "active", Value: active}), nil)
}

// --- groups -----------------------------------------------------------------

func (c *Connector) ListGroups(ctx context.Context) ([]connector.Group, error) {
	// Ask for members explicitly (RFC 7644 §3.9). Some providers, Keycloak
	// among them, leave members out of the list unless they are requested.
	// Naming one attribute drops the others, so displayName is named too.
	groups, err := list[group](ctx, c, "/Groups", url.Values{"attributes": {"displayName,members"}})
	if err != nil {
		return nil, err
	}
	out := make([]connector.Group, len(groups))
	for i, g := range groups {
		out[i] = connector.Group{ID: g.ID, Name: g.DisplayName}
		for _, m := range g.Members {
			out[i].Members = append(out[i].Members, m.Value)
		}
	}
	return out, nil
}

func (c *Connector) CreateGroup(ctx context.Context, name string) (string, error) {
	var created group
	if err := c.do(ctx, http.MethodPost, "/Groups", group{Schemas: []string{schemaGroup}, DisplayName: name}, &created); err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", fmt.Errorf("scim: create group %q: response has no id", name)
	}
	return created.ID, nil
}

func (c *Connector) AddMember(ctx context.Context, groupID, userID string) error {
	return c.do(ctx, http.MethodPatch, "/Groups/"+url.PathEscape(groupID),
		newPatch(patchOp{Op: "add", Path: "members", Value: []member{{Value: userID}}}), nil)
}

func (c *Connector) RemoveMember(ctx context.Context, groupID, userID string) error {
	return c.do(ctx, http.MethodPatch, "/Groups/"+url.PathEscape(groupID),
		newPatch(patchOp{Op: "remove", Path: fmt.Sprintf("members[value eq %q]", userID)}), nil)
}
