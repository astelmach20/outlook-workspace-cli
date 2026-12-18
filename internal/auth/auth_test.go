package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveLoadAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "tokens.json")
	m := &Manager{CachePath: path, Now: func() time.Time { return time.Unix(100, 0) }}
	want := Tokens{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 3600}
	if err := m.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := m.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.RefreshToken != "refresh" || got.SavedAt != 100 {
		t.Fatalf("unexpected tokens: %+v", got)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
}

func TestAccessTokenRefreshRotatesToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("refresh_token") != "old-refresh" {
			t.Errorf("refresh token = %q", r.Form.Get("refresh_token"))
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(Tokens{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "tokens.json")
	m := &Manager{ClientID: "client", Scopes: defaultScopes, CachePath: path, HTTP: server.Client(), Now: time.Now}
	// Override the tenant with a complete test URL by using a transport rewrite.
	m.Tenant = "ignored"
	m.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host, r.URL.Path = "http", server.Listener.Addr().String(), "/token"
		return http.DefaultTransport.RoundTrip(r)
	})
	if err := m.Save(Tokens{RefreshToken: "old-refresh"}); err != nil {
		t.Fatal(err)
	}
	got, err := m.AccessToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != "new-access" {
		t.Fatalf("access token = %q", got)
	}
	saved, _ := m.Load()
	if saved.RefreshToken != "new-refresh" {
		t.Fatalf("refresh token was not rotated: %+v", saved)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExternalAccessTokenSkipsOAuth(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "tokens.json")
	t.Setenv("OWS_ACCESS_TOKEN", "  agent-vault-outlook-placeholder \n")
	t.Setenv("OWS_CLIENT_ID", "")
	t.Setenv("OWS_TOKEN_CACHE", cache)
	m, err := New()
	if err != nil {
		t.Fatalf("New() without OWS_CLIENT_ID in external mode: %v", err)
	}
	token, err := m.AccessToken(context.Background())
	if err != nil || token != "agent-vault-outlook-placeholder" {
		t.Fatalf("AccessToken = %q, %v", token, err)
	}
	if _, err := m.Login(context.Background(), nil); err == nil {
		t.Fatal("Login should fail in external-token mode")
	}
	if _, err := m.Logout(); err == nil {
		t.Fatal("Logout should fail in external-token mode")
	}
	if status := Status(m); status["mode"] != "external_access_token" {
		t.Fatalf("status = %v", status)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("token cache must not be touched, stat err = %v", err)
	}
}

func TestNewRequiresClientIDWithoutExternalToken(t *testing.T) {
	t.Setenv("OWS_ACCESS_TOKEN", "")
	t.Setenv("OWS_CLIENT_ID", "")
	if _, err := New(); err == nil {
		t.Fatal("New() should fail without OWS_CLIENT_ID or OWS_ACCESS_TOKEN")
	}
}

func TestAccessTokenRefreshPreservesCachedMailScopes(t *testing.T) {
	var requestedScope string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		requestedScope = r.Form.Get("scope")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(Tokens{AccessToken: "mail-access", RefreshToken: "new-refresh", Scope: "openid profile User.Read Mail.ReadWrite Mail.Send", ExpiresIn: 3600})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "tokens.json")
	m := &Manager{ClientID: "client", Tenant: "consumers", Scopes: defaultScopes, CachePath: path, HTTP: server.Client(), Now: time.Now}
	m.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host, r.URL.Path = "http", server.Listener.Addr().String(), "/token"
		return http.DefaultTransport.RoundTrip(r)
	})
	if err := m.Save(Tokens{RefreshToken: "old-refresh", Scope: "openid profile User.Read Mail.ReadWrite Mail.Send"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AccessToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requestedScope != "openid profile User.Read Mail.ReadWrite Mail.Send offline_access" {
		t.Fatalf("refresh requested unexpected scopes: %q", requestedScope)
	}
}

func TestAccessTokenRefreshKeepsScopeWhenOmittedInResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(Tokens{AccessToken: "mail-access", RefreshToken: "new-refresh", ExpiresIn: 3600})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "tokens.json")
	m := &Manager{ClientID: "client", Tenant: "consumers", Scopes: defaultScopes, CachePath: path, HTTP: server.Client(), Now: time.Now}
	m.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host, r.URL.Path = "http", server.Listener.Addr().String(), "/token"
		return http.DefaultTransport.RoundTrip(r)
	})
	wantScope := "openid profile User.Read Mail.ReadWrite Mail.Send"
	if err := m.Save(Tokens{RefreshToken: "old-refresh", Scope: wantScope}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AccessToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, _ := m.Load()
	if saved.Scope != wantScope {
		t.Fatalf("saved scope = %q, want %q", saved.Scope, wantScope)
	}
}
