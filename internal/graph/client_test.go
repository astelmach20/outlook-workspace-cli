package graph

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

type staticToken string

func (s staticToken) AccessToken(context.Context) (string, error) { return string(s), nil }

func TestDoAddsAuthAndImmutableIDPreference(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("Prefer"); got != `IdType="ImmutableId", outlook.body-content-type="text"` {
			t.Errorf("prefer = %q", got)
		}
		if got := r.URL.Query().Get("$top"); got != "5" {
			t.Errorf("top = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
	}))
	defer server.Close()
	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	if _, err := c.Do(context.Background(), http.MethodGet, "/me/messages", url.Values{"$top": {"5"}}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestDoRetriesThrottleUsingRetryAfter(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "slow", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer server.Close()
	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	if _, err := c.Do(context.Background(), http.MethodGet, "/me", nil, nil); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d", attempts)
	}
}

func TestDoDoesNotRetrySendOnServerError(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		http.Error(w, "uncertain send result", http.StatusInternalServerError)
	}))
	defer server.Close()
	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	if _, err := c.Do(context.Background(), http.MethodPost, "/me/sendMail", nil, map[string]any{"message": map[string]any{}}); err == nil {
		t.Fatal("expected server error")
	}
	if attempts != 1 {
		t.Fatalf("send attempts = %d; a retry could duplicate mail", attempts)
	}
}

func TestAllFollowsNextLink(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()
	page := 0
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page++
		w.Header().Set("Content-Type", "application/json")
		if page == 1 {
			json.NewEncoder(w).Encode(map[string]any{"value": []any{"a"}, "@odata.nextLink": server.URL + "/next"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"value": []any{"b"}})
	})
	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	result, err := c.All(context.Background(), "/messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result["count"] != 2 {
		t.Fatalf("result = %#v", result)
	}
}
