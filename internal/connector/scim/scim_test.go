package scim

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ksc/internal/auth"
	"ksc/internal/connector"
	"ksc/internal/model"
)

type recorder struct {
	reqs []string // "METHOD path body"
}

func newServer(t *testing.T, rec *recorder) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /scim/v2/Users", func(w http.ResponseWriter, r *http.Request) {
		// Two pages of one user each.
		if r.URL.Query().Get("startIndex") == "1" {
			fmt.Fprint(w, `{"totalResults":2,"Resources":[{"id":"a","userName":"ann@x.io","name":{"givenName":"Ann"},
				"emails":[{"value":"other@x.io"},{"value":"ann@x.io","primary":true}]}]}`)
			return
		}
		fmt.Fprint(w, `{"totalResults":2,"Resources":[{"id":"b","userName":"bob@x.io","active":false}]}`)
	})
	// Like Keycloak: members only when requested, and naming attributes
	// drops the ones not named.
	mux.HandleFunc("GET /scim/v2/Groups", func(w http.ResponseWriter, r *http.Request) {
		attrs := "," + r.URL.Query().Get("attributes") + ","
		g := map[string]any{"id": "g"}
		if attrs == ",," || strings.Contains(attrs, ",displayName,") {
			g["displayName"] = "design"
		}
		if strings.Contains(attrs, ",members,") {
			g["members"] = []map[string]string{{"value": "a"}}
		}
		json.NewEncoder(w).Encode(map[string]any{"totalResults": 1, "Resources": []any{g}})
	})
	record := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Content-Type") != "application/scim+json" {
			http.Error(w, "bad headers", 400)
			return
		}
		body, _ := io.ReadAll(r.Body)
		rec.reqs = append(rec.reqs, r.Method+" "+r.URL.Path+" "+string(body))
		if r.Method == http.MethodPost {
			fmt.Fprint(w, `{"id":"new"}`)
		}
	}
	mux.HandleFunc("POST /scim/v2/", record)
	mux.HandleFunc("PUT /scim/v2/", record)
	mux.HandleFunc("PATCH /scim/v2/", record)
	mux.HandleFunc("DELETE /scim/v2/", record)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newConn(t *testing.T, srv *httptest.Server, opts map[string]string) connector.Connector {
	t.Helper()
	c, err := New(connector.Settings{URL: srv.URL + "/scim/v2/", Auth: auth.Static("tok"), HTTP: srv.Client(),
		DecodeOptions: func(v any) error {
			data, _ := json.Marshal(opts)
			return json.Unmarshal(data, v)
		}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestListGroupsRequestsMembersExplicitly(t *testing.T) {
	c := newConn(t, newServer(t, &recorder{}), nil)
	groups, err := c.ListGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Name != "design" || strings.Join(groups[0].Members, ",") != "a" {
		t.Errorf("groups: %+v", groups)
	}
}

func TestListUsersPagesAndReadsPrimaryEmail(t *testing.T) {
	c := newConn(t, newServer(t, &recorder{}), nil)
	users, err := c.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 {
		t.Fatalf("got %d users", len(users))
	}
	if u := users[0]; u.ID != "a" || !u.Active || u.Profile.Email != "ann@x.io" || u.Profile.GivenName != "Ann" {
		t.Errorf("ann: %+v", u)
	}
	if users[1].Active {
		t.Errorf("bob should be inactive")
	}
}

func TestWritesUseScimPayloads(t *testing.T) {
	rec := &recorder{}
	c := newConn(t, newServer(t, rec), map[string]string{"UserName": "username", "Deactivate": "delete"})
	ctx := context.Background()
	ann := model.User{ID: "kc1", Username: "ann", Email: "ann@x.io", FirstName: "Ann", LastName: "Lee", Enabled: true}

	if id, err := c.CreateUser(ctx, ann); err != nil || id != "new" {
		t.Fatalf("create: %q %v", id, err)
	}
	must(t, c.SetUserActive(ctx, "a", true))
	must(t, c.SetUserActive(ctx, "a", false))
	must(t, c.AddMember(ctx, "g", "a"))
	must(t, c.RemoveMember(ctx, "g", "a"))

	want := []string{
		`POST /scim/v2/Users {"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"kc1","userName":"ann","name":{"givenName":"Ann","familyName":"Lee"},"displayName":"Ann Lee","emails":[{"value":"ann@x.io","type":"work","primary":true}],"active":true}`,
		`PATCH /scim/v2/Users/a {"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":true}]}`,
		`DELETE /scim/v2/Users/a `,
		`PATCH /scim/v2/Groups/g {"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"a"}]}]}`,
		`PATCH /scim/v2/Groups/g {"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[value eq \"a\"]"}]}`,
	}
	if got := strings.Join(rec.reqs, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("requests\n got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func TestSuspendIsPatchActiveFalseByDefault(t *testing.T) {
	rec := &recorder{}
	c := newConn(t, newServer(t, rec), nil)
	must(t, c.SetUserActive(context.Background(), "a", false))
	want := `PATCH /scim/v2/Users/a {"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`
	if len(rec.reqs) != 1 || rec.reqs[0] != want {
		t.Errorf("got %q", rec.reqs)
	}
}

func TestInvalidOptionIsRejected(t *testing.T) {
	_, err := New(connector.Settings{DecodeOptions: func(v any) error {
		v.(*Options).Deactivate = "explode"
		return nil
	}})
	if err == nil {
		t.Fatal("want error")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
