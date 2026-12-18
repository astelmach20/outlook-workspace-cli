package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

func TestDownloadStripsAuthOnCrossHostRedirect(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("Authorization leaked to redirect host: %q", auth)
		}
		w.Write([]byte("file-body"))
	}))
	defer cdn.Close()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("api authorization = %q", got)
		}
		http.Redirect(w, r, cdn.URL+"/blob", http.StatusFound)
	}))
	defer api.Close()

	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = api.URL, api.Client()
	var buf bytes.Buffer
	n, err := c.Download(context.Background(), "/me/drive/items/1/content", nil, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 || buf.String() != "file-body" {
		t.Fatalf("got %d bytes %q", n, buf.String())
	}
}

func TestUploadSessionMultiChunkAndValidation(t *testing.T) {
	var received []byte
	var ranges []string

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/me/drive/root:/big.bin:/createUploadSession":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"uploadUrl": server.URL + "/upload-target?tempauth=SECRET"})
		case r.Method == http.MethodPut && r.URL.Path == "/upload-target":
			if auth := r.Header.Get("Authorization"); auth != "" {
				t.Errorf("uploadUrl should not receive Authorization header: %q", auth)
			}
			ranges = append(ranges, r.Header.Get("Content-Range"))
			chunk, _ := io.ReadAll(r.Body)
			received = append(received, chunk...)
			w.Header().Set("Content-Type", "application/json")
			if len(received) < 500 {
				w.WriteHeader(http.StatusAccepted)
				json.NewEncoder(w).Encode(map[string]any{"nextExpectedRanges": []string{fmt.Sprintf("%d-499", len(received))}})
				return
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": "big-id", "size": len(received)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	c.UploadChunkSize = 200
	payload := bytes.Repeat([]byte("a"), 500)
	res, err := c.UploadSession(context.Background(), "/me/drive/root:/big.bin:/createUploadSession", bytes.NewReader(payload), int64(len(payload)), "replace")
	if err != nil {
		t.Fatal(err)
	}
	wantRanges := []string{"bytes 0-199/500", "bytes 200-399/500", "bytes 400-499/500"}
	if len(received) != 500 || len(ranges) != 3 {
		t.Fatalf("received=%d ranges=%v", len(received), ranges)
	}
	for i := range wantRanges {
		if ranges[i] != wantRanges[i] {
			t.Fatalf("range[%d] = %q, want %q", i, ranges[i], wantRanges[i])
		}
	}
	if m, _ := res.(map[string]any); m["id"] != "big-id" {
		t.Fatalf("res = %#v", res)
	}
}

func TestUploadSessionFailsIfFinalChunkReturnsAccepted(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			json.NewEncoder(w).Encode(map[string]any{"uploadUrl": server.URL + "/upload"})
			return
		}
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]any{"nextExpectedRanges": []string{"500-"}})
	}))
	defer server.Close()

	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	payload := bytes.Repeat([]byte("b"), 500)
	if _, err := c.UploadSession(context.Background(), "/me/drive/root:/b.bin:/createUploadSession", bytes.NewReader(payload), 500, "replace"); err == nil {
		t.Fatal("expected error when final chunk returns HTTP 202 Accepted")
	}
}

type failingUploadTransport struct {
	base http.RoundTripper
}

func (f failingUploadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut {
		return nil, errors.New("connection reset by peer")
	}
	return f.base.RoundTrip(r)
}

func TestUploadSessionRedactsUploadURLOnTransportError(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"uploadUrl": server.URL + "/upload-secret?tempauth=TOPSECRET_TOKEN"})
	}))
	defer server.Close()

	c := New(staticToken("secret"))
	c.BaseURL = server.URL
	c.HTTP = &http.Client{Transport: failingUploadTransport{base: server.Client().Transport}}
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	payload := []byte("hello")
	_, err := c.UploadSession(context.Background(), "/me/drive/root:/s.bin:/createUploadSession", bytes.NewReader(payload), int64(len(payload)), "replace")
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), "TOPSECRET_TOKEN") || strings.Contains(err.Error(), "upload-secret") {
		t.Fatalf("upload URL leaked into error: %v", err)
	}
}

func TestUploadSessionRecoversFromServerOffsetAfter416(t *testing.T) {
	var received []byte
	putCount := 0
	getCount := 0
	saw416 := false

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/me/drive/root:/r.bin:/createUploadSession":
			json.NewEncoder(w).Encode(map[string]any{"uploadUrl": server.URL + "/upload-resume"})
		case r.Method == http.MethodGet && r.URL.Path == "/upload-resume":
			getCount++
			if getCount == 1 {
				// First status check fails so the retry replays bytes 0-199 and triggers HTTP 416.
				http.Error(w, "status unavailable", http.StatusServiceUnavailable)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"nextExpectedRanges": []string{fmt.Sprintf("%d-399", len(received))}})
		case r.Method == http.MethodPut && r.URL.Path == "/upload-resume":
			putCount++
			chunk, _ := io.ReadAll(r.Body)
			if putCount == 1 {
				received = append(received, chunk...)
				http.Error(w, "temporary error after commit", http.StatusServiceUnavailable)
				return
			}
			if r.Header.Get("Content-Range") == "bytes 0-199/400" {
				saw416 = true
				http.Error(w, "range already uploaded", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			received = append(received, chunk...)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": "resumed-id", "size": len(received)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	c.UploadChunkSize = 200
	payload := append(bytes.Repeat([]byte("x"), 200), bytes.Repeat([]byte("y"), 200)...)
	res, err := c.UploadSession(context.Background(), "/me/drive/root:/r.bin:/createUploadSession", bytes.NewReader(payload), int64(len(payload)), "replace")
	if err != nil {
		t.Fatal(err)
	}
	if !saw416 || getCount < 2 {
		t.Fatalf("expected HTTP 416 recovery path (saw416=%v getCount=%d)", saw416, getCount)
	}
	if !bytes.Equal(received, payload) {
		t.Fatalf("received %d bytes, mismatch with payload", len(received))
	}
	if m, _ := res.(map[string]any); m["id"] != "resumed-id" {
		t.Fatalf("res = %#v", res)
	}
}

func TestUploadSessionRejectsStalledAcceptedOffset(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			json.NewEncoder(w).Encode(map[string]any{"uploadUrl": server.URL + "/upload-stalled"})
			return
		}
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]any{"nextExpectedRanges": []string{"0-499"}})
	}))
	defer server.Close()

	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	c.UploadChunkSize = 200
	payload := bytes.Repeat([]byte("z"), 500)
	if _, err := c.UploadSession(context.Background(), "/me/drive/root:/z.bin:/createUploadSession", bytes.NewReader(payload), int64(len(payload)), "replace"); err == nil {
		t.Fatal("expected error when server reports unchanged offset in nextExpectedRanges")
	}
}

func TestDownloadTimesOutOnStalledBody(t *testing.T) {
	block := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(block)

	c := New(staticToken("secret"))
	c.BaseURL = server.URL
	c.HTTP = server.Client()
	c.Retries = 0
	c.TransferIdleTimeout = 150 * time.Millisecond

	var buf bytes.Buffer
	_, err := c.Download(context.Background(), "/me/drive/items/stalled/content", nil, &buf)
	if err == nil {
		t.Fatal("expected timeout error on stalled download body")
	}
}

func TestDownloadRejectsNon200SuccessStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("half"))
	}))
	defer server.Close()

	c := New(staticToken("secret"))
	c.BaseURL, c.HTTP = server.URL, server.Client()
	var buf bytes.Buffer
	if _, err := c.Download(context.Background(), "/me/drive/items/1/content", nil, &buf); err == nil {
		t.Fatal("expected error for HTTP 206 Partial Content")
	}
}
