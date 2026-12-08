package outline

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ksc/internal/auth"
	"ksc/internal/connector"
)

type fakeOutline struct {
	calls []string
}

func (f *fakeOutline) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request", 400)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		offset := int(asFloat(body["offset"]))

		switch method {
		case "auth.info":
			fmt.Fprint(w, `{"data":{"user":{"id":"admin"}}}`)
		case "users.list":
			if body["filter"] != "all" {
				t.Errorf("users.list must include suspended users, got filter %v", body["filter"])
			}
			// 101 users: a full page, then one more.
			var users []map[string]any
			for i := offset; i < 101 && i < offset+100; i++ {
				users = append(users, map[string]any{"id": fmt.Sprint("o", i), "email": fmt.Sprint("u", i, "@x.io"), "isSuspended": i == 7})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": users})
		case "groups.list":
			fmt.Fprint(w, `{"data":{"groups":[{"id":"g1","name":"design"}],"groupMemberships":[]}}`)
		case "groups.memberships":
			fmt.Fprint(w, `{"data":{"users":[{"id":"o1"},{"id":"o2"}]}}`)
		case "groups.create":
			fmt.Fprintf(w, `{"data":{"id":"g-new","name":%q}}`, body["name"])
		default:
			f.calls = append(f.calls, fmt.Sprintf("%s %v", method, body))
			fmt.Fprint(w, `{"ok":true}`)
		}
	})
}

func asFloat(v any) float64 { f, _ := v.(float64); return f }

func newConn(t *testing.T) (connector.Connector, *fakeOutline) {
	t.Helper()
	f := &fakeOutline{}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	c, err := New(connector.Settings{URL: srv.URL, Auth: auth.Static("tok"), HTTP: srv.Client(), DecodeOptions: func(any) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return c, f
}

func TestListUsersPagesAndMapsSuspension(t *testing.T) {
	c, _ := newConn(t)
	users, err := c.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 101 {
		t.Fatalf("got %d users", len(users))
	}
	if users[7].Active || !users[8].Active || users[100].Key != "u100@x.io" {
		t.Errorf("unexpected mapping: %+v %+v %+v", users[7], users[8], users[100])
	}
}

func TestListGroupsFetchesAllMemberships(t *testing.T) {
	c, _ := newConn(t)
	groups, err := c.ListGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Name != "design" || strings.Join(groups[0].Members, ",") != "o1,o2" {
		t.Errorf("groups: %+v", groups)
	}
}

func TestWritesCallOutlineMethods(t *testing.T) {
	c, f := newConn(t)
	ctx := context.Background()
	if _, err := c.ListUsers(ctx); err != nil { // learns the API key owner
		t.Fatal(err)
	}
	if id, err := c.CreateGroup(ctx, "design"); err != nil || id != "g-new" {
		t.Fatalf("create group: %q %v", id, err)
	}
	for _, err := range []error{
		c.AddMember(ctx, "g1", "o3"),
		c.RemoveMember(ctx, "g1", "o2"),
		c.SetUserActive(ctx, "o7", true),
		c.SetUserActive(ctx, "o8", false),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := "groups.add_user map[id:g1 userId:o3]\ngroups.remove_user map[id:g1 userId:o2]\nusers.activate map[id:o7]\nusers.suspend map[id:o8]"
	if got := strings.Join(f.calls, "\n"); got != want {
		t.Errorf("calls\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRefusesToSuspendApiKeyOwner(t *testing.T) {
	c, f := newConn(t)
	if _, err := c.ListUsers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.SetUserActive(context.Background(), "admin", false); err == nil {
		t.Fatal("want error")
	}
	if len(f.calls) != 0 {
		t.Errorf("no call expected, got %q", f.calls)
	}
}
