//go:build integration

// Integration test against a real Keycloak (one image per version line in
// test/keycloak/<line>/Dockerfile).
//
//	docker build -t ksc-it-keycloak test/keycloak/latest
//	docker run -d --rm -p 18080:8080 ksc-it-keycloak
//	KSC_IT_KEYCLOAK_URL=http://localhost:18080 go test -tags integration ./internal/keycloak/
//
// The test creates its own realm with a service-account client, users and
// nested groups, then reads everything back through Client.Read exactly as
// KSC does in production.
package keycloak

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ksc/internal/httpx"
)

const itRealm = "ksc-it"

type admin struct {
	t     *testing.T
	base  string
	token string
	http  *http.Client
}

func (a *admin) do(method, path string, body, out any) {
	a.t.Helper()
	err := httpx.Do(context.Background(), a.http, httpx.Request{
		Method: method, URL: a.base + "/admin/realms" + path, Body: body, Out: out, Bearer: a.token,
	})
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
}

// create POSTs and returns the new object's ID from the Location header.
func (a *admin) create(path string, body any) string {
	a.t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, a.base+"/admin/realms"+path, strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.http.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		a.t.Fatalf("POST %s: HTTP %d", path, resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	return loc[strings.LastIndex(loc, "/")+1:]
}

func adminLogin(t *testing.T, base string, c *http.Client) *admin {
	t.Helper()
	form := url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {"admin"}, "password": {"admin"}}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	// Keycloak may still be starting: retry for up to three minutes.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err := httpx.Do(context.Background(), c, httpx.Request{
			Method: http.MethodPost, URL: base + "/realms/master/protocol/openid-connect/token",
			Form: []byte(form.Encode()), Out: &out,
		})
		if err == nil {
			return &admin{t: t, base: base, token: out.AccessToken, http: c}
		}
		if time.Now().After(deadline) {
			t.Fatalf("keycloak not ready at %s: %v", base, err)
		}
		time.Sleep(2 * time.Second)
	}
}

func TestIntegrationReadAgainstRealKeycloak(t *testing.T) {
	base := strings.TrimRight(os.Getenv("KSC_IT_KEYCLOAK_URL"), "/")
	if base == "" {
		t.Skip("KSC_IT_KEYCLOAK_URL not set")
	}
	c := &http.Client{Timeout: 30 * time.Second}
	a := adminLogin(t, base, c)

	// Fresh realm on every run.
	var se *httpx.StatusError
	if err := httpx.Do(context.Background(), c, httpx.Request{Method: http.MethodDelete,
		URL: base + "/admin/realms/" + itRealm, Bearer: a.token}); err != nil && !(errors.As(err, &se) && se.Status == 404) {
		t.Fatal(err)
	}
	a.create("", map[string]any{"realm": itRealm, "enabled": true})
	r := "/" + itRealm

	// Service-account client with exactly the roles the README documents.
	clientUUID := a.create(r+"/clients", map[string]any{
		"clientId": "ksc", "publicClient": false, "serviceAccountsEnabled": true,
		"standardFlowEnabled": false, "secret": "it-secret",
	})
	var sa struct {
		ID string `json:"id"`
	}
	a.do(http.MethodGet, r+"/clients/"+clientUUID+"/service-account-user", nil, &sa)
	var rm []struct {
		ID string `json:"id"`
	}
	a.do(http.MethodGet, r+"/clients?clientId=realm-management", nil, &rm)
	var roles []map[string]any
	for _, name := range []string{"view-users", "query-groups"} {
		var role map[string]any
		a.do(http.MethodGet, r+"/clients/"+rm[0].ID+"/roles/"+name, nil, &role)
		roles = append(roles, role)
	}
	a.do(http.MethodPost, r+"/users/"+sa.ID+"/role-mappings/clients/"+rm[0].ID, roles, nil)

	// Keycloak >= 26.8 only accepts Admin API tokens that carry the
	// kc-admin-api client scope. Older versions have no such scope.
	var scopes []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	a.do(http.MethodGet, r+"/client-scopes", nil, &scopes)
	for _, s := range scopes {
		if s.Name == "kc-admin-api" {
			a.do(http.MethodPut, r+"/clients/"+clientUUID+"/default-client-scopes/"+s.ID, nil, nil)
		}
	}

	// 120 users so paging is exercised; user 7 is disabled.
	ids := map[string]string{}
	for i := 0; i < 120; i++ {
		name := fmt.Sprintf("user%03d", i)
		ids[name] = a.create(r+"/users", map[string]any{
			"username": name, "email": name + "@example.com", "firstName": "First", "lastName": name,
			"enabled": i != 7, "emailVerified": true,
		})
	}

	// teams -> wiki-design -> wiki-ux
	teams := a.create(r+"/groups", map[string]any{"name": "teams"})
	design := a.create(r+"/groups/"+teams+"/children", map[string]any{"name": "wiki-design"})
	ux := a.create(r+"/groups/"+design+"/children", map[string]any{"name": "wiki-ux"})
	join := func(user, group string) { a.do(http.MethodPut, r+"/users/"+ids[user]+"/groups/"+group, nil, nil) }
	join("user001", design)
	join("user002", design)
	join("user002", ux)
	join("user007", ux)

	// Read as KSC does.
	kc := &Client{BaseURL: base, Realm: itRealm, ClientID: "ksc", ClientSecret: "it-secret", HTTP: c}
	dir, err := kc.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(dir.Users) != 120 {
		t.Fatalf("users: got %d, want 120 (service account must not be listed)", len(dir.Users))
	}
	byName := map[string]string{} // Keycloak ID -> username
	for _, u := range dir.Users {
		byName[u.ID] = u.Username
		if u.Username == "user007" && u.Enabled {
			t.Error("user007 should be disabled")
		}
		if u.Username == "user001" && (u.Email != "user001@example.com" || u.FirstName != "First" || u.LastName != "user001") {
			t.Errorf("user001 profile: %+v", u)
		}
	}

	var got []string
	for _, g := range dir.Groups {
		var members []string
		for _, id := range g.Members {
			members = append(members, byName[id])
		}
		sort.Strings(members)
		got = append(got, fmt.Sprintf("%s %s %v", g.Name, g.Path, members))
	}
	sort.Strings(got)
	want := []string{
		"teams /teams []",
		"wiki-design /teams/wiki-design [user001 user002]",
		"wiki-ux /teams/wiki-design/wiki-ux [user002 user007]",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("groups\n got: %q\nwant: %q", got, want)
	}
}
