package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientCredentialsCachesUntilShortlyBeforeExpiry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != "ksc" ||
			r.Form.Get("client_secret") != "s3cret" || r.Form.Get("scope") != "scim" {
			http.Error(w, "bad form", 400)
			return
		}
		calls++
		fmt.Fprintf(w, `{"access_token":"tok%d","expires_in":300}`, calls)
	}))
	defer srv.Close()

	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cc := &ClientCredentials{TokenURL: srv.URL, ClientID: "ksc", ClientSecret: "s3cret", Scope: "scim",
		HTTP: srv.Client(), now: func() time.Time { return clock }}
	ctx := context.Background()

	for _, step := range []struct {
		advance time.Duration
		want    string
	}{
		{0, "tok1"},
		{4 * time.Minute, "tok1"},                // 1 min left: still cached
		{31 * time.Second, "tok2"},               // inside the 30 s margin: refreshed
		{4*time.Minute + 29*time.Second, "tok2"}, // 31 s left on tok2
	} {
		clock = clock.Add(step.advance)
		got, err := cc.Token(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != step.want {
			t.Fatalf("after +%v: got %s, want %s", step.advance, got, step.want)
		}
	}
	if calls != 2 {
		t.Errorf("token endpoint called %d times, want 2", calls)
	}
}

func TestClientCredentialsReportsEndpointErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"unauthorized_client"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	cc := &ClientCredentials{TokenURL: srv.URL, ClientID: "ksc", ClientSecret: "wrong", HTTP: srv.Client()}
	if _, err := cc.Token(context.Background()); err == nil {
		t.Fatal("want error")
	}
}
