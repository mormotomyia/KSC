package keycloak

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestUnauthorizedAdminCallExplainsAdminScope(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /realms/r/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"access_token":"tok"}`)
	})
	mux.HandleFunc("GET /admin/realms/r/users", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"HTTP 401 Unauthorized"}`, http.StatusUnauthorized)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, Realm: "r", ClientID: "ksc", ClientSecret: "s", HTTP: srv.Client()}
	_, err := c.Read(context.Background())
	if err == nil || !strings.Contains(err.Error(), "kc-admin-api") {
		t.Fatalf("want hint about kc-admin-api, got %v", err)
	}
}

func TestReadPagesUsersAndWalksNestedGroups(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /realms/r/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_secret") != "s3cret" {
			http.Error(w, "bad creds", 401)
			return
		}
		fmt.Fprint(w, `{"access_token":"tok"}`)
	})
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "no", 401)
				return
			}
			h(w, r)
		}
	}
	// 150 users: two pages of 100.
	mux.HandleFunc("GET /admin/realms/r/users", auth(func(w http.ResponseWriter, r *http.Request) {
		var first int
		fmt.Sscan(r.URL.Query().Get("first"), &first)
		var page []map[string]any
		for i := first; i < 150 && i < first+100; i++ {
			page = append(page, map[string]any{"id": fmt.Sprint("u", i), "username": fmt.Sprint("user", i),
				"email": fmt.Sprint("user", i, "@x.io"), "enabled": i != 3})
		}
		json.NewEncoder(w).Encode(page)
	}))
	// Keycloak >= 23 style: children served separately.
	mux.HandleFunc("GET /admin/realms/r/groups", auth(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"id":"g1","name":"teams","path":"/teams","subGroupCount":1,"attributes":{"outline-sync":["true"]}}]`)
	}))
	mux.HandleFunc("GET /admin/realms/r/groups/g1/children", auth(func(w http.ResponseWriter, r *http.Request) {
		// Keycloak < 23 style below this level: subgroups inline.
		fmt.Fprint(w, `[{"id":"g2","name":"wiki-design","path":"/teams/wiki-design","subGroups":[
			{"id":"g3","name":"wiki-ux","path":"/teams/wiki-design/wiki-ux"}]}]`)
	}))
	members := map[string]string{"g1": `[]`, "g2": `[{"id":"u1"},{"id":"u2"}]`, "g3": `[{"id":"u2"}]`}
	mux.HandleFunc("GET /admin/realms/r/groups/{id}/members", auth(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, members[r.PathValue("id")])
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/", Realm: "r", ClientID: "ksc", ClientSecret: "s3cret", HTTP: srv.Client()}
	dir, err := c.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(dir.Users) != 150 {
		t.Fatalf("users: got %d, want 150", len(dir.Users))
	}
	if u := dir.Users[3]; u.Enabled || u.Email != "user3@x.io" {
		t.Errorf("user 3: %+v", u)
	}
	var got []string
	for _, g := range dir.Groups {
		got = append(got, fmt.Sprint(g.Path, g.Members))
	}
	want := []string{"/teams[]", "/teams/wiki-design[u1 u2]", "/teams/wiki-design/wiki-ux[u2]"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("groups\n got: %q\nwant: %q", got, want)
	}
	if v := dir.Groups[0].Attributes["outline-sync"]; !reflect.DeepEqual(v, []string{"true"}) {
		t.Errorf("group attributes not read: %v", dir.Groups[0].Attributes)
	}
}
