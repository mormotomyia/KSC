//go:build e2e

// End-to-end test: the real ksc binary, the real config file ksc.e2e.yaml,
// a real Keycloak as source and Keycloak's SCIM API as target.
//
//	docker compose -f test/e2e/compose.yaml up -d --build
//	KSC_E2E=1 go test -tags e2e -count=1 -v ./test/e2e/
//	docker compose -f test/e2e/compose.yaml down
//
// The test recreates both realms from realms/*.json on every run, so it can
// be repeated against the same Keycloak.
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ksc/internal/httpx"
)

const (
	base   = "http://localhost:18080" // must match ksc.e2e.yaml and the SCIM audience in the target realm
	source = "ksc-source"
	target = "ksc-target"
)

func TestEndToEndKeycloakToKeycloakSCIM(t *testing.T) {
	if os.Getenv("KSC_E2E") == "" {
		t.Skip("set KSC_E2E=1 and start test/e2e/compose.yaml")
	}
	kc := login(t)
	kc.recreateRealm(source, "realms/ksc-source-realm.json")
	kc.recreateRealm(target, "realms/ksc-target-realm.json")
	ksc := buildKSC(t)

	t.Log("dry run changes nothing")
	out := ksc.run(t, "-dry-run")
	for _, want := range []string{"would create user ann@example.com", "would create group \\\"design\\\""} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output lacks %q:\n%s", want, out)
		}
	}
	kc.expectTarget(t, map[string]bool{}, map[string][]string{})

	t.Log("first sync provisions users in scope and their groups")
	ksc.run(t)
	kc.expectTarget(t,
		map[string]bool{"ann@example.com": true, "bob@example.com": true, "cara@example.com": true},
		map[string][]string{
			"design": {"ann@example.com", "bob@example.com"},
			"ops":    {"bob@example.com", "cara@example.com"},
		})

	t.Log("second sync has nothing to do")
	expectNoChanges(t, ksc.run(t))

	t.Log("changes in the source reach the target")
	bob, dave, cara := kc.userID(source, "bob"), kc.userID(source, "dave"), kc.userID(source, "cara")
	kc.setEnabled(source, bob, false)                                                                       // offboarding
	kc.do(http.MethodPut, source, "/users/"+dave+"/groups/"+kc.groupID(source, "/target-access"), nil, nil) // gets access
	kc.do(http.MethodDelete, source, "/users/"+cara+"/groups/"+kc.groupID(source, "/teams/app-ops"), nil, nil)

	ksc.run(t)
	kc.expectTarget(t,
		map[string]bool{"ann@example.com": true, "bob@example.com": false, "cara@example.com": true, "dave@example.com": true},
		map[string][]string{
			"design": {"ann@example.com", "dave@example.com"},
			"ops":    {},
		})

	t.Log("and the next sync is quiet again")
	expectNoChanges(t, ksc.run(t))
}

func expectNoChanges(t *testing.T, out string) {
	t.Helper()
	if !strings.Contains(out, "changes=0") {
		t.Errorf("want a sync without changes, got:\n%s", out)
	}
}

// --- running ksc ------------------------------------------------------------

type kscBinary string

func buildKSC(t *testing.T) kscBinary {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ksc")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/ksc")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ksc: %v\n%s", err, out)
	}
	return kscBinary(bin)
}

func (b kscBinary) run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(string(b), append([]string{"-config", "ksc.e2e.yaml"}, args...)...)
	cmd.Env = append(os.Environ(),
		"KSC_E2E_SOURCE_SECRET=e2e-source-secret",
		"KSC_E2E_TARGET_SECRET=e2e-target-secret")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ksc %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// --- Keycloak admin helpers (master realm admin) ----------------------------

type admin struct {
	t     *testing.T
	token string
	http  *http.Client
}

func login(t *testing.T) *admin {
	t.Helper()
	c := &http.Client{Timeout: 30 * time.Second}
	form := url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {"admin"}, "password": {"admin"}}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err := httpx.Do(context.Background(), c, httpx.Request{Method: http.MethodPost,
			URL: base + "/realms/master/protocol/openid-connect/token", Form: []byte(form.Encode()), Out: &out})
		if err == nil {
			return &admin{t: t, token: out.AccessToken, http: c}
		}
		if time.Now().After(deadline) {
			t.Fatalf("keycloak not ready at %s: %v", base, err)
		}
		time.Sleep(2 * time.Second)
	}
}

func (a *admin) do(method, realm, path string, body, out any) {
	a.t.Helper()
	u := base + "/admin/realms"
	if realm != "" {
		u += "/" + realm
	}
	if err := httpx.Do(context.Background(), a.http, httpx.Request{
		Method: method, URL: u + path, Body: body, Out: out, Bearer: a.token}); err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
}

func (a *admin) recreateRealm(name, file string) {
	a.t.Helper()
	var se *httpx.StatusError
	err := httpx.Do(context.Background(), a.http, httpx.Request{Method: http.MethodDelete,
		URL: base + "/admin/realms/" + name, Bearer: a.token})
	if err != nil && !(errors.As(err, &se) && se.Status == http.StatusNotFound) {
		a.t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		a.t.Fatal(err)
	}
	a.do(http.MethodPost, "", "", json.RawMessage(data), nil)
}

func (a *admin) userID(realm, username string) string {
	a.t.Helper()
	var users []struct{ ID string }
	a.do(http.MethodGet, realm, "/users?exact=true&username="+url.QueryEscape(username), nil, &users)
	if len(users) != 1 {
		a.t.Fatalf("user %s not found in %s", username, realm)
	}
	return users[0].ID
}

func (a *admin) groupID(realm, path string) string {
	a.t.Helper()
	var g struct{ ID string }
	a.do(http.MethodGet, realm, "/group-by-path"+path, nil, &g)
	return g.ID
}

func (a *admin) setEnabled(realm, id string, enabled bool) {
	a.t.Helper()
	var u map[string]any
	a.do(http.MethodGet, realm, "/users/"+id, nil, &u)
	u["enabled"] = enabled
	a.do(http.MethodPut, realm, "/users/"+id, u, nil)
}

// expectTarget compares the target realm with the wanted users (email ->
// enabled) and groups (name -> member emails).
func (a *admin) expectTarget(t *testing.T, users map[string]bool, groups map[string][]string) {
	t.Helper()
	var us []struct {
		Email   string
		Enabled bool
	}
	a.do(http.MethodGet, target, "/users?max=1000", nil, &us)
	gotUsers := map[string]bool{}
	for _, u := range us {
		gotUsers[u.Email] = u.Enabled
	}
	if !reflect.DeepEqual(gotUsers, users) {
		t.Errorf("target users\n got: %v\nwant: %v", gotUsers, users)
	}

	var gs []struct{ ID, Name string }
	a.do(http.MethodGet, target, "/groups?max=1000", nil, &gs)
	gotGroups := map[string][]string{}
	for _, g := range gs {
		var members []struct{ Email string }
		a.do(http.MethodGet, target, "/groups/"+g.ID+"/members?max=1000", nil, &members)
		emails := []string{}
		for _, m := range members {
			emails = append(emails, m.Email)
		}
		sort.Strings(emails)
		gotGroups[g.Name] = emails
	}
	if fmt.Sprint(gotGroups) != fmt.Sprint(groups) {
		t.Errorf("target groups\n got: %v\nwant: %v", gotGroups, groups)
	}
}
