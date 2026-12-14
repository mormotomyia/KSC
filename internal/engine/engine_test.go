package engine

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"ksc/internal/connector"
	"ksc/internal/model"
)

// fake is an in-memory target keyed by email.
type fake struct {
	caps   connector.Capabilities
	users  []connector.User
	groups []connector.Group
	calls  []string
	nextID int
}

func (f *fake) Capabilities() connector.Capabilities { return f.caps }
func (f *fake) UserKey(u model.User) string          { return u.Email }
func (f *fake) Profile(u model.User) connector.Profile {
	return connector.Profile{Email: u.Email, GivenName: u.FirstName, FamilyName: u.LastName}
}
func (f *fake) ListUsers(context.Context) ([]connector.User, error)   { return f.users, nil }
func (f *fake) ListGroups(context.Context) ([]connector.Group, error) { return f.groups, nil }
func (f *fake) id() string                                            { f.nextID++; return fmt.Sprintf("new%d", f.nextID) }
func (f *fake) CreateUser(_ context.Context, u model.User) (string, error) {
	id := f.id()
	f.calls = append(f.calls, "CreateUser "+u.Email+" = "+id)
	return id, nil
}
func (f *fake) UpdateUser(_ context.Context, id string, u model.User) error {
	f.calls = append(f.calls, "UpdateUser "+id)
	return nil
}
func (f *fake) SetUserActive(_ context.Context, id string, active bool) error {
	f.calls = append(f.calls, fmt.Sprintf("SetUserActive %s %v", id, active))
	return nil
}
func (f *fake) CreateGroup(_ context.Context, name string) (string, error) {
	id := f.id()
	f.calls = append(f.calls, "CreateGroup "+name+" = "+id)
	return id, nil
}
func (f *fake) AddMember(_ context.Context, g, u string) error {
	f.calls = append(f.calls, "AddMember "+g+" "+u)
	return nil
}
func (f *fake) RemoveMember(_ context.Context, g, u string) error {
	f.calls = append(f.calls, "RemoveMember "+g+" "+u)
	return nil
}

func kcUser(id, email string, enabled bool) model.User {
	return model.User{ID: id, Username: id, Email: email, FirstName: "F" + id, LastName: "L" + id, Enabled: enabled}
}

func tUser(id, email string, active bool, f *fake, u model.User) connector.User {
	return connector.User{ID: id, Key: email, Active: active, Profile: f.Profile(u)}
}

func run(t *testing.T, dir model.Directory, f *fake, scope Scope) (Plan, []string) {
	t.Helper()
	p, err := Build(context.Background(), dir, f, scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), f, p, nil); err != nil {
		t.Fatal(err)
	}
	return p, f.calls
}

func assertCalls(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("calls\n got: %q\nwant: %q", got, want)
	}
}

func TestCreatesMissingUserAndAddsItToNewGroup(t *testing.T) {
	ann := kcUser("1", "ann@x.io", true)
	dir := model.Directory{
		Users:  []model.User{ann},
		Groups: []model.Group{{ID: "g1", Name: "app-design", Path: "/app-design", Members: []string{"1"}}},
	}
	f := &fake{caps: connector.Capabilities{CreateUsers: true, UpdateUsers: true}}

	_, calls := run(t, dir, f, Scope{SyncGroups: true, GroupPrefix: "app-", StripPrefix: true})

	assertCalls(t, calls, []string{
		"CreateUser ann@x.io = new1",
		"CreateGroup design = new2",
		"AddMember new2 new1",
	})
}

func TestTargetWithoutUserCreationWaitsForFirstLogin(t *testing.T) {
	dir := model.Directory{
		Users:  []model.User{kcUser("1", "ann@x.io", true)},
		Groups: []model.Group{{ID: "g1", Name: "design", Members: []string{"1"}}},
	}
	f := &fake{groups: []connector.Group{{ID: "tg", Name: "design"}}}

	p, calls := run(t, dir, f, Scope{SyncGroups: true})

	assertCalls(t, calls, nil)
	if len(p.Notes) != 1 || p.Notes[0] != "pending ann@x.io: not in target yet (created on first login)" {
		t.Errorf("notes: %q", p.Notes)
	}
}

func TestDisabledKeycloakUserIsDeactivatedAndLeavesGroups(t *testing.T) {
	ann := kcUser("1", "ann@x.io", false)
	dir := model.Directory{
		Users:  []model.User{ann},
		Groups: []model.Group{{ID: "g1", Name: "design", Members: []string{"1"}}},
	}
	f := &fake{}
	f.users = []connector.User{tUser("t1", "ann@x.io", true, f, ann)}
	f.groups = []connector.Group{{ID: "tg", Name: "design", Members: []string{"t1"}}}

	_, calls := run(t, dir, f, Scope{SyncGroups: true})

	assertCalls(t, calls, []string{"RemoveMember tg t1", "SetUserActive t1 false"})
}

func TestUserOutsideScopeGroupIsDeactivated(t *testing.T) {
	ann, bob := kcUser("1", "ann@x.io", true), kcUser("2", "bob@x.io", true)
	dir := model.Directory{
		Users:  []model.User{ann, bob},
		Groups: []model.Group{{ID: "g1", Name: "wiki-users", Members: []string{"1"}}},
	}
	f := &fake{}
	f.users = []connector.User{tUser("t1", "ann@x.io", true, f, ann), tUser("t2", "bob@x.io", true, f, bob)}

	_, calls := run(t, dir, f, Scope{UserGroups: []string{"wiki-users"}})

	assertCalls(t, calls, []string{"SetUserActive t2 false"})
}

func TestUsersOfSeveralScopeGroupsAreUnioned(t *testing.T) {
	ann, bob, cara := kcUser("1", "ann@x.io", true), kcUser("2", "bob@x.io", true), kcUser("3", "cara@x.io", true)
	dir := model.Directory{
		Users: []model.User{ann, bob, cara},
		Groups: []model.Group{
			{ID: "g1", Name: "team-a", Members: []string{"1"}},
			{ID: "g2", Name: "team-b", Members: []string{"2", "1"}},
		},
	}
	f := &fake{}
	f.users = []connector.User{tUser("t1", "ann@x.io", true, f, ann), tUser("t2", "bob@x.io", true, f, bob), tUser("t3", "cara@x.io", true, f, cara)}

	_, calls := run(t, dir, f, Scope{UserGroups: []string{"team-a", "team-b"}})

	// ann and bob are in one of the groups, cara is in neither and is deactivated.
	assertCalls(t, calls, []string{"SetUserActive t3 false"})
}

func TestUnknownTargetUserIsLeftAloneUnlessDeactivateMissing(t *testing.T) {
	f := &fake{users: []connector.User{{ID: "t9", Key: "local@x.io", Active: true}}}

	p, calls := run(t, model.Directory{}, f, Scope{})
	assertCalls(t, calls, nil)
	if len(p.Notes) != 1 {
		t.Errorf("want an 'unmanaged' note, got %q", p.Notes)
	}

	f.calls = nil
	_, calls = run(t, model.Directory{}, f, Scope{DeactivateMissing: true})
	assertCalls(t, calls, []string{"SetUserActive t9 false"})
}

func TestIgnoredUsersAreNeverTouched(t *testing.T) {
	admin := kcUser("1", "Admin@x.io", false) // disabled in Keycloak
	dir := model.Directory{
		Users:  []model.User{admin},
		Groups: []model.Group{{ID: "g1", Name: "design"}},
	}
	f := &fake{}
	f.users = []connector.User{tUser("t1", "admin@x.io", true, f, admin)}
	f.groups = []connector.Group{{ID: "tg", Name: "design", Members: []string{"t1"}}}

	_, calls := run(t, dir, f, Scope{SyncGroups: true, DeactivateMissing: true, Ignore: []string{"ADMIN@x.io"}})

	assertCalls(t, calls, nil)
}

func TestReactivatesAndUpdatesChangedProfile(t *testing.T) {
	ann := kcUser("1", "ann@x.io", true)
	f := &fake{caps: connector.Capabilities{UpdateUsers: true}}
	f.users = []connector.User{{ID: "t1", Key: "ann@x.io", Active: false, Profile: connector.Profile{Email: "ann@x.io", GivenName: "Old"}}}

	_, calls := run(t, model.Directory{Users: []model.User{ann}}, f, Scope{})

	assertCalls(t, calls, []string{"SetUserActive t1 true", "UpdateUser t1"})
}

func TestInSyncTargetProducesNoOps(t *testing.T) {
	ann := kcUser("1", "ann@x.io", true)
	dir := model.Directory{
		Users:  []model.User{ann},
		Groups: []model.Group{{ID: "g1", Name: "design", Members: []string{"1"}}},
	}
	f := &fake{caps: connector.Capabilities{CreateUsers: true, UpdateUsers: true}}
	f.users = []connector.User{tUser("t1", "ann@x.io", true, f, ann)}
	f.groups = []connector.Group{{ID: "tg", Name: "design", Members: []string{"t1"}}}

	p, _ := run(t, dir, f, Scope{SyncGroups: true})

	if len(p.Ops) != 0 {
		t.Errorf("want no ops, got %v", p.Ops)
	}
}

func TestGroupsSelectedByPrefixOrAttribute(t *testing.T) {
	ann := kcUser("1", "ann@x.io", true)
	dir := model.Directory{
		Users: []model.User{ann},
		Groups: []model.Group{
			{ID: "g1", Name: "booking", Members: []string{"1"}, Attributes: map[string][]string{"outline-sync": {"true"}}},
			{ID: "g2", Name: "team-ops", Members: []string{"1"}},
			{ID: "g3", Name: "sales", Members: []string{"1"}, Attributes: map[string][]string{"outline-sync": {"no"}}},
			{ID: "g4", Name: "admins", Members: []string{"1"}},
		},
	}
	f := &fake{}
	f.users = []connector.User{tUser("t1", "ann@x.io", true, f, ann)}

	_, calls := run(t, dir, f, Scope{SyncGroups: true, GroupPrefix: "team-", GroupAttribute: "outline-sync", GroupAttributeValue: "true"})

	// booking is selected by its attribute, team-ops by its prefix (name kept
	// because StripPrefix is off). sales has the wrong value, admins neither.
	var created []string
	for _, c := range calls {
		if strings.HasPrefix(c, "CreateGroup ") {
			created = append(created, strings.Fields(c)[1])
		}
	}
	if want := []string{"booking", "team-ops"}; !reflect.DeepEqual(created, want) {
		t.Errorf("created groups: got %q want %q", created, want)
	}
}

func TestGroupsOutsidePrefixAndUnmanagedTargetGroupsAreIgnored(t *testing.T) {
	ann := kcUser("1", "ann@x.io", true)
	dir := model.Directory{
		Users:  []model.User{ann},
		Groups: []model.Group{{ID: "g1", Name: "admins", Members: []string{"1"}}},
	}
	f := &fake{}
	f.users = []connector.User{tUser("t1", "ann@x.io", true, f, ann)}
	f.groups = []connector.Group{{ID: "tg", Name: "handmade", Members: []string{"t1"}}}

	_, calls := run(t, dir, f, Scope{SyncGroups: true, GroupPrefix: "wiki-"})

	assertCalls(t, calls, nil)
}

func TestMissingScopeGroupIsAnError(t *testing.T) {
	_, err := Build(context.Background(), model.Directory{}, &fake{}, Scope{UserGroups: []string{"nope"}})
	if err == nil {
		t.Fatal("want error")
	}
}
