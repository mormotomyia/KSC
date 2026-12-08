// Package connector defines the plug-in boundary between the sync engine and
// a target system.
//
// A connector is a thin CRUD adapter. It holds no sync logic: listing the
// current state, creating, updating and (de)activating is all it does. The
// engine decides what to change.
package connector

import (
	"context"
	"net/http"

	"ksc/internal/auth"
	"ksc/internal/model"
)

// Capabilities tells the engine what a target supports, so it can skip
// operations instead of failing on them.
type Capabilities struct {
	// CreateUsers is false for targets that create users on first SSO login
	// (e.g. Outline). The engine then waits until the user shows up.
	CreateUsers bool
	// UpdateUsers is false for targets whose profile data comes from SSO.
	UpdateUsers bool
}

// Profile is the part of a user a connector maps into its target. The engine
// compares Profile(desired) with the target user's Profile to detect drift,
// so a connector only fills fields it actually writes.
type Profile struct {
	UserName   string
	Email      string
	GivenName  string
	FamilyName string
}

// User is a user as it currently exists in the target.
type User struct {
	ID      string // the target's own ID
	Key     string // match key; compared with Connector.UserKey (case-insensitively)
	Active  bool
	Profile Profile
}

// Group is a group as it currently exists in the target.
type Group struct {
	ID      string
	Name    string
	Members []string // target user IDs
}

// Connector is implemented once per kind of target system.
type Connector interface {
	Capabilities() Capabilities

	// UserKey returns the value that identifies u in the target, for example
	// the email address. Users are matched on this key. "" means u cannot be
	// represented in the target (e.g. no email) and is skipped.
	UserKey(u model.User) string
	// Profile maps u into the fields this connector writes.
	Profile(u model.User) Profile

	ListUsers(ctx context.Context) ([]User, error)
	CreateUser(ctx context.Context, u model.User) (id string, err error)
	UpdateUser(ctx context.Context, id string, u model.User) error
	SetUserActive(ctx context.Context, id string, active bool) error

	ListGroups(ctx context.Context) ([]Group, error)
	CreateGroup(ctx context.Context, name string) (id string, err error)
	AddMember(ctx context.Context, groupID, userID string) error
	RemoveMember(ctx context.Context, groupID, userID string) error
}

// Settings is what every connector gets from the target's configuration.
type Settings struct {
	URL string
	// Auth yields the bearer token for each request: a fixed token
	// (tokenEnv) or OAuth 2.0 client credentials (oauth2) from the config.
	Auth auth.TokenSource
	HTTP *http.Client
	// DecodeOptions decodes the target's connector-specific `options:` block
	// into v. It is a no-op when the block is absent.
	DecodeOptions func(v any) error
}

// Factory builds a connector from its settings.
type Factory func(s Settings) (Connector, error)
