package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const DefaultBaseURL = "https://graph.microsoft.com/v1.0"

type TokenSource interface {
	AccessToken(context.Context) (string, error)
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
	Tokens  TokenSource
	Retries int
	Sleep   func(context.Context, time.Duration) error
}

type Error struct {
	Status  int
	Payload any
}

func (e *Error) Error() string {
	return fmt.Sprintf("Microsoft Graph returned HTTP %d: %v", e.Status, e.Payload)
}

func New(tokens TokenSource) *Client {
	return &Client{
		BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 60 * time.Second}, Tokens: tokens, Retries: 3,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

func (c *Client) Do(ctx context.Context, method, path string, params url.Values, body any) (any, error) {
	token, err := c.Tokens.AccessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := path
	if !strings.HasPrefix(endpoint, "https://") && !strings.HasPrefix(endpoint, "http://") {
		endpoint = strings.TrimRight(c.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
	}
	if len(params) > 0 {
		separator := "?"
		if strings.Contains(endpoint, "?") {
			separator = "&"
		}
		endpoint += separator + params.Encode()
	}
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Prefer", `IdType="ImmutableId", outlook.body-content-type="text"`)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		safeServerRetry := (method == http.MethodGet || method == http.MethodHead) && resp.StatusCode >= 500
		if (resp.StatusCode == http.StatusTooManyRequests || safeServerRetry) && attempt < c.Retries {
			wait := retryDelay(resp.Header.Get("Retry-After"), attempt)
			if err := c.Sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var value any
			if json.Unmarshal(raw, &value) != nil {
				value = string(raw)
			}
			return nil, &Error{Status: resp.StatusCode, Payload: value}
		}
		if len(raw) == 0 {
			return nil, nil
		}
		if strings.Contains(resp.Header.Get("Content-Type"), "json") {
			var value any
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, err
			}
			return value, nil
		}
		return raw, nil
	}
}

func retryDelay(header string, attempt int) time.Duration {
	if seconds, err := strconv.Atoi(header); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	return time.Duration(1<<attempt) * time.Second
}

func (c *Client) All(ctx context.Context, path string, params url.Values) (map[string]any, error) {
	values := make([]any, 0)
	next := path
	for next != "" {
		result, err := c.Do(ctx, http.MethodGet, next, params, nil)
		if err != nil {
			return nil, err
		}
		params = nil
		page, ok := result.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unexpected page response: %T", result)
		}
		if pageValues, ok := page["value"].([]any); ok {
			values = append(values, pageValues...)
		}
		next, _ = page["@odata.nextLink"].(string)
	}
	return map[string]any{"value": values, "count": len(values)}, nil
}
