// Package engine computes and applies the changes that bring one target in
// line with Keycloak. All sync decisions live here; connectors only execute.
//
// Every run is a full reconciliation: read desired state from Keycloak, read
// actual state from the target, diff, apply. Missed events cannot exist.
package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"ksc/internal/connector"
	"ksc/internal/model"
)

// Scope selects which users and groups a target receives.
type Scope struct {
	UserGroups        []string // only direct members of these Keycloak groups (union); empty = all users
	DeactivateMissing bool     // deactivate target users unknown to Keycloak
	Ignore            []string // user keys never touched
	SyncGroups        bool
	GroupPrefix       string
	StripPrefix       bool
	// GroupAttribute selects groups that carry this Keycloak attribute (with
	// GroupAttributeValue if set). Groups are selected by the prefix, by the
	// attribute, or by both. With neither set, all groups are selected.
	GroupAttribute      string
	GroupAttributeValue string
}

type OpKind int

// Ops are applied in this order: users must exist before they join groups.
const (
	CreateUser OpKind = iota
	ActivateUser
	UpdateUser
	CreateGroup
	AddMember
	RemoveMember
	DeactivateUser
)

func (k OpKind) String() string {
	return [...]string{"create user", "activate user", "update user", "create group", "add member", "remove member", "deactivate user"}[k]
}

// Op is one change to the target.
type Op struct {
	Kind          OpKind
	UserKey       string
	User          model.User // desired user, for create and update
	TargetUserID  string     // known target user ID ("" if created by this plan)
	Group         string     // target group name
	TargetGroupID string     // known target group ID ("" if created by this plan)
}

func (o Op) String() string {
	switch o.Kind {
	case CreateGroup:
		return fmt.Sprintf("%s %q", o.Kind, o.Group)
	case AddMember, RemoveMember:
		return fmt.Sprintf("%s %s -> %q", o.Kind, o.UserKey, o.Group)
	default:
		return fmt.Sprintf("%s %s", o.Kind, o.UserKey)
	}
}

// Plan is the result of a diff. Notes explain things KSC deliberately skipped.
type Plan struct {
	Ops   []Op
	Notes []string
}

// Build reads the target's current state and diffs it against dir.
func Build(ctx context.Context, dir model.Directory, conn connector.Connector, scope Scope) (Plan, error) {
	users, err := conn.ListUsers(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("list users: %w", err)
	}
	var groups []connector.Group
	if scope.SyncGroups {
		if groups, err = conn.ListGroups(ctx); err != nil {
			return Plan{}, fmt.Errorf("list groups: %w", err)
		}
	}
	return Diff(dir, users, groups, conn, scope)
}

func norm(key string) string { return strings.ToLower(strings.TrimSpace(key)) }

// Diff is the pure part of Build. conn is only used for Capabilities,
// UserKey and Profile.
func Diff(dir model.Directory, actualUsers []connector.User, actualGroups []connector.Group, conn connector.Connector, scope Scope) (Plan, error) {
	var p Plan
	caps := conn.Capabilities()

	ignored := map[string]bool{}
	for _, k := range scope.Ignore {
		ignored[norm(k)] = true
	}

	// Which Keycloak users are in scope for this target?
	inScope := map[string]bool{} // Keycloak user ID
	if len(scope.UserGroups) == 0 {
		for _, u := range dir.Users {
			inScope[u.ID] = true
		}
	} else {
		for _, name := range scope.UserGroups {
			found := false
			for _, g := range dir.Groups {
				if g.Name == name {
					found = true
					for _, id := range g.Members {
						inScope[id] = true
					}
				}
			}
			if !found {
				return Plan{}, fmt.Errorf("user scope group %q not found in Keycloak", name)
			}
		}
	}

	// known: every Keycloak user that maps to a key. desired: the in-scope ones.
	known := map[string]bool{}
	desired := map[string]model.User{}
	keyOf := map[string]string{} // Keycloak user ID -> key
	for _, u := range dir.Users {
		k := norm(conn.UserKey(u))
		if k == "" {
			if inScope[u.ID] {
				p.Notes = append(p.Notes, fmt.Sprintf("skip %s: no key for this target (missing email?)", u.Username))
			}
			continue
		}
		if ignored[k] {
			continue
		}
		known[k] = true
		if inScope[u.ID] {
			if prev, dup := desired[k]; dup {
				p.Notes = append(p.Notes, fmt.Sprintf("skip %s: key %s also used by %s", u.Username, k, prev.Username))
				continue
			}
			desired[k] = u
			keyOf[u.ID] = k
		}
	}

	actual := map[string]connector.User{}
	keyByTargetID := map[string]string{}
	for _, u := range actualUsers {
		k := norm(u.Key)
		actual[k] = u
		keyByTargetID[u.ID] = k
	}

	// willBeActive: keys that are active in the target after this plan.
	willBeActive := map[string]bool{}

	for _, k := range sortedKeys(desired) {
		du := desired[k]
		tu, exists := actual[k]
		switch {
		case !exists && !du.Enabled:
			// Disabled in Keycloak and absent in target: nothing to do.
		case !exists && caps.CreateUsers:
			p.Ops = append(p.Ops, Op{Kind: CreateUser, UserKey: k, User: du})
			willBeActive[k] = true
		case !exists:
			p.Notes = append(p.Notes, fmt.Sprintf("pending %s: not in target yet (created on first login)", k))
		case !du.Enabled:
			if tu.Active {
				p.Ops = append(p.Ops, Op{Kind: DeactivateUser, UserKey: k, TargetUserID: tu.ID})
			}
		default:
			if !tu.Active {
				p.Ops = append(p.Ops, Op{Kind: ActivateUser, UserKey: k, TargetUserID: tu.ID})
			}
			if caps.UpdateUsers && conn.Profile(du) != tu.Profile {
				p.Ops = append(p.Ops, Op{Kind: UpdateUser, UserKey: k, User: du, TargetUserID: tu.ID})
			}
			willBeActive[k] = true
		}
	}

	// Target users outside the desired set.
	for _, k := range sortedKeys(actual) {
		tu := actual[k]
		if _, ok := desired[k]; ok || ignored[k] || !tu.Active {
			continue
		}
		if known[k] || scope.DeactivateMissing {
			p.Ops = append(p.Ops, Op{Kind: DeactivateUser, UserKey: k, TargetUserID: tu.ID})
		} else {
			p.Notes = append(p.Notes, fmt.Sprintf("unmanaged %s: not in Keycloak, left alone (see users.deactivateMissing)", k))
		}
	}

	if scope.SyncGroups {
		diffGroups(&p, dir, actualGroups, scope, keyOf, willBeActive, keyByTargetID, actual, ignored)
	}

	sort.SliceStable(p.Ops, func(i, j int) bool { return p.Ops[i].Kind < p.Ops[j].Kind })
	return p, nil
}

// hasAttribute reports whether the group has the attribute, and with a value
// set, whether one of its values equals that value.
func hasAttribute(g model.Group, name, value string) bool {
	values, ok := g.Attributes[name]
	if !ok {
		return false
	}
	if value == "" {
		return true
	}
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func diffGroups(p *Plan, dir model.Directory, actualGroups []connector.Group, scope Scope,
	keyOf map[string]string, willBeActive map[string]bool, keyByTargetID map[string]string, actual map[string]connector.User,
	ignored map[string]bool) {

	// Desired groups: target name -> member keys.
	want := map[string]map[string]bool{}
	source := map[string]string{} // target name -> Keycloak path, to report collisions
	for _, g := range dir.Groups {
		byPrefix := scope.GroupPrefix != "" && strings.HasPrefix(g.Name, scope.GroupPrefix)
		byAttribute := scope.GroupAttribute != "" && hasAttribute(g, scope.GroupAttribute, scope.GroupAttributeValue)
		noRule := scope.GroupPrefix == "" && scope.GroupAttribute == ""
		if !byPrefix && !byAttribute && !noRule {
			continue
		}
		name := g.Name
		if byPrefix && scope.StripPrefix {
			name = strings.TrimPrefix(name, scope.GroupPrefix)
		}
		if name == "" {
			continue
		}
		if prev, dup := source[name]; dup {
			p.Notes = append(p.Notes, fmt.Sprintf("groups %s and %s both map to %q: members merged", prev, g.Path, name))
		} else {
			want[name] = map[string]bool{}
			source[name] = g.Path
		}
		for _, id := range g.Members {
			if k, ok := keyOf[id]; ok && willBeActive[k] {
				want[name][k] = true
			}
		}
	}

	have := map[string]connector.Group{}
	for _, g := range actualGroups {
		have[g.Name] = g
	}

	for _, name := range sortedKeys(want) {
		members := want[name]
		tg, exists := have[name]
		if !exists {
			p.Ops = append(p.Ops, Op{Kind: CreateGroup, Group: name})
		}
		current := map[string]bool{}
		for _, uid := range tg.Members {
			current[uid] = true
		}
		for _, k := range sortedKeys(members) {
			if tu, ok := actual[k]; ok && current[tu.ID] {
				continue
			}
			p.Ops = append(p.Ops, Op{Kind: AddMember, Group: name, TargetGroupID: tg.ID, UserKey: k, TargetUserID: actual[k].ID})
		}
		for _, uid := range tg.Members {
			k, known := keyByTargetID[uid]
			if known && (members[k] || ignored[k]) {
				continue
			}
			label := k
			if !known {
				label = "target-user:" + uid
			}
			p.Ops = append(p.Ops, Op{Kind: RemoveMember, Group: name, TargetGroupID: tg.ID, UserKey: label, TargetUserID: uid})
		}
	}
}

// Apply executes the plan. It keeps going after a failed op and returns all
// errors joined; the next run retries whatever is still out of sync.
func Apply(ctx context.Context, conn connector.Connector, p Plan, onOp func(Op, error)) error {
	userIDs := map[string]string{} // key -> target ID, for users created now
	groupIDs := map[string]string{}
	var errs []error

	for _, op := range p.Ops {
		err := apply(ctx, conn, op, userIDs, groupIDs)
		if onOp != nil {
			onOp(op, err)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", op, err))
		}
	}
	return errors.Join(errs...)
}

func apply(ctx context.Context, conn connector.Connector, op Op, userIDs, groupIDs map[string]string) error {
	userID := op.TargetUserID
	if userID == "" {
		userID = userIDs[op.UserKey]
	}
	groupID := op.TargetGroupID
	if groupID == "" {
		groupID = groupIDs[op.Group]
	}

	switch op.Kind {
	case CreateUser:
		id, err := conn.CreateUser(ctx, op.User)
		if err == nil {
			userIDs[op.UserKey] = id
		}
		return err
	case ActivateUser:
		return conn.SetUserActive(ctx, userID, true)
	case DeactivateUser:
		return conn.SetUserActive(ctx, userID, false)
	case UpdateUser:
		return conn.UpdateUser(ctx, userID, op.User)
	case CreateGroup:
		id, err := conn.CreateGroup(ctx, op.Group)
		if err == nil {
			groupIDs[op.Group] = id
		}
		return err
	case AddMember, RemoveMember:
		if userID == "" || groupID == "" {
			return errors.New("user or group was not created")
		}
		if op.Kind == AddMember {
			return conn.AddMember(ctx, groupID, userID)
		}
		return conn.RemoveMember(ctx, groupID, userID)
	}
	return fmt.Errorf("unknown op kind %d", op.Kind)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
