// Package model holds KSC's system-neutral view of users and groups.
//
// The source (Keycloak) fills it; connectors translate it into their target's
// own representation. Nothing in here knows about SCIM, Outline or Keycloak.
package model

import "strings"

// User is a person as Keycloak knows them.
type User struct {
	ID        string // Keycloak user ID
	Username  string
	Email     string
	FirstName string
	LastName  string
	Enabled   bool
}

// DisplayName returns "First Last", falling back to the username.
func (u User) DisplayName() string {
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" {
		return u.Username
	}
	return name
}

// Group is a Keycloak group with its direct members.
type Group struct {
	ID      string   // Keycloak group ID
	Name    string   // group name (not the full path)
	Path    string   // full path, e.g. /teams/outline-engineering
	Members []string // Keycloak user IDs of direct members
	// Attributes are the group's Keycloak attributes (name -> values).
	Attributes map[string][]string
}

// Directory is everything KSC reads from the source in one run.
type Directory struct {
	Users  []User
	Groups []Group
}
