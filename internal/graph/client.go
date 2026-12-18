package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultBaseURL             = "https://graph.microsoft.com/v1.0"
	SimpleUploadMaxBytes       = 4 * 1024 * 1024
	UploadSessionChunkSize     = 10 * 320 * 1024
	DefaultTransferIdleTimeout = 60 * time.Second
)

type TokenSource interface {
	AccessToken(context.Context) (string, error)
}

type Client struct {
	BaseURL             string
	HTTP                *http.Client
	Tokens              TokenSource
	Retries             int
	Sleep               func(context.Context, time.Duration) error
	UploadChunkSize     int
	TransferIdleTimeout time.Duration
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

func (c *Client) endpointURL(path string, params url.Values) string {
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
	return endpoint
}

func (c *Client) Do(ctx context.Context, method, path string, params url.Values, body any) (any, error) {
	token, err := c.Tokens.AccessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := c.endpointURL(path, params)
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
			return nil, parseGraphError(resp.StatusCode, raw)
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

func parseGraphError(status int, raw []byte) error {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		value = string(raw)
	}
	return &Error{Status: status, Payload: value}
}

type idleTimeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *idleTimeoutConn) Read(p []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Read(p)
}

func (c *idleTimeoutConn) Write(p []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Write(p)
}

func (c *Client) transferHTTPClient(stripAuthOnRedirect bool) *http.Client {
	httpClient := *c.HTTP
	// Large transfers should not fail due to a fixed total-body client timeout;
	// instead bound per-I/O inactivity on the underlying connection.
	httpClient.Timeout = 0
	idleTimeout := c.TransferIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = DefaultTransferIdleTimeout
	}
	wrapTransport := func(base *http.Transport) *http.Transport {
		tr := base.Clone()
		if tr.ResponseHeaderTimeout == 0 {
			tr.ResponseHeaderTimeout = idleTimeout
		}
		origDial := tr.DialContext
		if origDial == nil {
			dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
			origDial = dialer.DialContext
		}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := origDial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &idleTimeoutConn{Conn: conn, timeout: idleTimeout}, nil
		}
		return tr
	}
	if httpClient.Transport == nil {
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			httpClient.Transport = wrapTransport(dt)
		}
	} else if tr, ok := httpClient.Transport.(*http.Transport); ok {
		httpClient.Transport = wrapTransport(tr)
	}
	if stripAuthOnRedirect {
		origCheckRedirect := httpClient.CheckRedirect
		httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after %d redirects", len(via))
			}
			if len(via) > 0 && req.URL.Host != via[0].URL.Host {
				req.Header.Del("Authorization")
				req.Header.Del("Prefer")
			}
			if origCheckRedirect != nil {
				return origCheckRedirect(req, via)
			}
			return nil
		}
	}
	return &httpClient
}

func redactURLError(err error, op string) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s: %w", op, urlErr.Err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

func (c *Client) Download(ctx context.Context, path string, params url.Values, dst io.Writer) (int64, error) {
	token, err := c.Tokens.AccessToken(ctx)
	if err != nil {
		return 0, err
	}
	endpoint := c.endpointURL(path, params)
	httpClient := c.transferHTTPClient(true)
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, redactURLError(err, "download request failed")
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < c.Retries {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			wait := retryDelay(resp.Header.Get("Retry-After"), attempt)
			if err := c.Sleep(ctx, wait); err != nil {
				return 0, err
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return 0, fmt.Errorf("unexpected HTTP %d from download endpoint (expected 200 OK)", resp.StatusCode)
			}
			return 0, parseGraphError(resp.StatusCode, raw)
		}
		n, copyErr := io.Copy(dst, resp.Body)
		closeErr := resp.Body.Close()
		if copyErr != nil {
			return n, copyErr
		}
		if closeErr != nil {
			return n, closeErr
		}
		if resp.ContentLength >= 0 && n != resp.ContentLength {
			return n, fmt.Errorf("incomplete download: got %d of %d bytes", n, resp.ContentLength)
		}
		return n, nil
	}
}

func (c *Client) PutContent(ctx context.Context, path string, params url.Values, content []byte, contentType string) (any, error) {
	token, err := c.Tokens.AccessToken(ctx)
	if err != nil {
		return nil, err
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	endpoint := c.endpointURL(path, params)
	httpClient := c.transferHTTPClient(false)
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(content))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", contentType)
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, redactURLError(err, "upload request failed")
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < c.Retries {
			wait := retryDelay(resp.Header.Get("Retry-After"), attempt)
			if err := c.Sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil, fmt.Errorf("unexpected HTTP %d from upload endpoint (expected 200 or 201)", resp.StatusCode)
			}
			return nil, parseGraphError(resp.StatusCode, raw)
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("upload completed with HTTP %d but empty response body", resp.StatusCode)
		}
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("decode upload response: %w", err)
		}
		return value, nil
	}
}

func (c *Client) UploadSession(ctx context.Context, createSessionPath string, r io.ReadSeeker, size int64, conflictBehavior string) (any, error) {
	if size <= 0 {
		return nil, fmt.Errorf("upload session requires positive size, got %d", size)
	}
	if conflictBehavior == "" {
		conflictBehavior = "replace"
	}
	sessionRaw, err := c.Do(ctx, http.MethodPost, createSessionPath, nil, map[string]any{
		"item": map[string]any{
			"@microsoft.graph.conflictBehavior": conflictBehavior,
		},
	})
	if err != nil {
		return nil, err
	}
	session, ok := sessionRaw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected upload session response: %T", sessionRaw)
	}
	uploadURL, _ := session["uploadUrl"].(string)
	if uploadURL == "" {
		return nil, fmt.Errorf("upload session response missing uploadUrl")
	}

	chunkSize := c.UploadChunkSize
	if chunkSize <= 0 {
		chunkSize = UploadSessionChunkSize
	}
	httpClient := c.transferHTTPClient(false)
	buf := make([]byte, chunkSize)
	var offset int64
	retriesUsed := 0
	for offset < size {
		if _, err := r.Seek(offset, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek upload stream to offset %d: %w", offset, err)
		}
		toRead := int64(len(buf))
		if remaining := size - offset; remaining < toRead {
			toRead = remaining
		}
		n, err := io.ReadFull(r, buf[:toRead])
		if err != nil {
			return nil, fmt.Errorf("read upload chunk at offset %d: %w", offset, err)
		}
		chunk := buf[:n]
		end := offset + int64(n) - 1
		contentRange := fmt.Sprintf("bytes %d-%d/%d", offset, end, size)

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(chunk))
		if err != nil {
			return nil, fmt.Errorf("build upload chunk request at offset %d: %w", offset, err)
		}
		req.ContentLength = int64(len(chunk))
		req.Header.Set("Content-Range", contentRange)
		req.Header.Set("Content-Type", "application/octet-stream")

		resp, err := httpClient.Do(req)
		if err != nil {
			if retriesUsed < c.Retries {
				retriesUsed++
				if waitErr := c.Sleep(ctx, retryDelay("", retriesUsed-1)); waitErr != nil {
					return nil, waitErr
				}
				if serverOffset, ok, statusErr := c.queryUploadSessionOffset(ctx, httpClient, uploadURL); statusErr == nil && ok {
					if serverOffset >= size {
						return nil, fmt.Errorf("upload session reports complete offset %d after transport error without final item response", serverOffset)
					}
					offset = serverOffset
					continue
				}
				continue
			}
			return nil, redactURLError(err, fmt.Sprintf("upload chunk at offset %d failed", offset))
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			if retriesUsed < c.Retries {
				retriesUsed++
				if waitErr := c.Sleep(ctx, retryDelay("", retriesUsed-1)); waitErr != nil {
					return nil, waitErr
				}
				if serverOffset, ok, statusErr := c.queryUploadSessionOffset(ctx, httpClient, uploadURL); statusErr == nil && ok {
					offset = serverOffset
				}
				continue
			}
			return nil, fmt.Errorf("read upload chunk response at offset %d: %w", offset, readErr)
		}

		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) && retriesUsed < c.Retries {
			retriesUsed++
			wait := retryDelay(resp.Header.Get("Retry-After"), retriesUsed-1)
			if waitErr := c.Sleep(ctx, wait); waitErr != nil {
				return nil, waitErr
			}
			if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				if serverOffset, ok, statusErr := c.queryUploadSessionOffset(ctx, httpClient, uploadURL); statusErr == nil && ok {
					if serverOffset < 0 || serverOffset >= size {
						return nil, fmt.Errorf("upload session recovery returned invalid offset %d for %d-byte upload", serverOffset, size)
					}
					offset = serverOffset
				} else if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
					return nil, parseGraphError(resp.StatusCode, raw)
				}
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, parseGraphError(resp.StatusCode, raw)
		}

		var chunkResult any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &chunkResult); err != nil {
				return nil, fmt.Errorf("decode upload chunk response at offset %d: %w", offset, err)
			}
		}

		nextOffset := offset + int64(n)
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			if nextOffset < size {
				return nil, fmt.Errorf("upload completed prematurely at offset %d of %d bytes", nextOffset, size)
			}
			if chunkResult == nil {
				return nil, fmt.Errorf("upload completed with HTTP %d but empty response body", resp.StatusCode)
			}
			return chunkResult, nil
		}
		if resp.StatusCode == http.StatusAccepted {
			if nextOffset >= size {
				return nil, fmt.Errorf("upload session did not finalize after final chunk (HTTP 202): %v", chunkResult)
			}
			if serverOffset, ok := parseNextExpectedOffset(chunkResult); ok {
				if serverOffset <= offset || serverOffset >= size {
					return nil, fmt.Errorf("upload session out of sync: server expects byte offset %d, client sent %d-%d", serverOffset, offset, end)
				}
				offset = serverOffset
			} else {
				offset = nextOffset
			}
			retriesUsed = 0
			continue
		}
		return nil, fmt.Errorf("unexpected HTTP %d during upload session at offset %d", resp.StatusCode, offset)
	}
	return nil, errors.New("upload session ended without completion response")
}

func (c *Client) queryUploadSessionOffset(ctx context.Context, httpClient *http.Client, uploadURL string) (int64, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uploadURL, nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, false, redactURLError(err, "query upload session failed")
	}
	raw, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		return 0, false, readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, false, parseGraphError(resp.StatusCode, raw)
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0, false, err
	}
	offset, ok := parseNextExpectedOffset(payload)
	return offset, ok, nil
}

func parseNextExpectedOffset(resp any) (int64, bool) {
	m, ok := resp.(map[string]any)
	if !ok {
		return 0, false
	}
	ranges, ok := m["nextExpectedRanges"].([]any)
	if !ok || len(ranges) == 0 {
		return 0, false
	}
	first, _ := ranges[0].(string)
	startStr, _, _ := strings.Cut(first, "-")
	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil {
		return 0, false
	}
	return start, true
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
