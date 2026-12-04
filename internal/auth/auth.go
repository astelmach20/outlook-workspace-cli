package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const defaultScopes = "openid profile offline_access User.Read Mail.ReadWrite Mail.Send"

type Tokens struct {
	TokenType    string `json:"token_type,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	SavedAt      int64  `json:"saved_at,omitempty"`
}

type OAuthError struct {
	ErrorCode        string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

type Manager struct {
	ClientID  string
	Tenant    string
	Scopes    string
	CachePath string
	// StaticToken is set from OWS_ACCESS_TOKEN. With it the CLI does no OAuth
	// of its own: every Graph request carries this value as the bearer token.
	StaticToken string
	HTTP        *http.Client
	Now         func() time.Time
}

func New() (*Manager, error) {
	if token := strings.TrimSpace(os.Getenv("OWS_ACCESS_TOKEN")); token != "" {
		return &Manager{StaticToken: token, HTTP: &http.Client{Timeout: 60 * time.Second}, Now: time.Now}, nil
	}
	clientID := strings.TrimSpace(os.Getenv("OWS_CLIENT_ID"))
	if clientID == "" {
		return nil, errors.New("OWS_CLIENT_ID is not set; see `ows auth setup`")
	}
	tenant := strings.TrimSpace(os.Getenv("OWS_TENANT"))
	if tenant == "" {
		tenant = "common"
	}
	scopes := strings.TrimSpace(os.Getenv("OWS_SCOPES"))
	if scopes == "" {
		scopes = defaultScopes
	}
	return &Manager{
		ClientID: clientID, Tenant: tenant, Scopes: scopes,
		CachePath: TokenCachePath(), HTTP: &http.Client{Timeout: 60 * time.Second}, Now: time.Now,
	}, nil
}

func ConfigDir() string {
	if dir := os.Getenv("OWS_CONFIG_DIR"); dir != "" {
		return dir
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "ows")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "ows")
}

func TokenCachePath() string {
	if path := os.Getenv("OWS_TOKEN_CACHE"); path != "" {
		return path
	}
	return filepath.Join(ConfigDir(), "tokens.json")
}

func (m *Manager) endpoint(name string) string {
	return "https://login.microsoftonline.com/" + url.PathEscape(m.Tenant) + "/oauth2/v2.0/" + name
}

func (m *Manager) postForm(ctx context.Context, endpoint string, values url.Values, result any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
		return resp.StatusCode, fmt.Errorf("decode OAuth response: %w", err)
	}
	return resp.StatusCode, nil
}

func (m *Manager) Load() (Tokens, error) {
	data, err := os.ReadFile(m.CachePath)
	if errors.Is(err, os.ErrNotExist) {
		return Tokens{}, nil
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("read token cache: %w", err)
	}
	var tokens Tokens
	if err := json.Unmarshal(data, &tokens); err != nil {
		return Tokens{}, fmt.Errorf("parse token cache: %w", err)
	}
	return tokens, nil
}

func (m *Manager) Save(tokens Tokens) error {
	tokens.SavedAt = m.Now().Unix()
	if err := os.MkdirAll(filepath.Dir(m.CachePath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.CachePath + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmp, 0o600); err != nil {
			return err
		}
	}
	return os.Rename(tmp, m.CachePath)
}

type deviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int64  `json:"expires_in"`
	Interval        int64  `json:"interval"`
	Message         string `json:"message"`
	OAuthError
}

var errStaticToken = errors.New("OWS_ACCESS_TOKEN is set, so ows does not manage a login; unset it to use `ows auth login`")

func (m *Manager) Login(ctx context.Context, messages io.Writer) (Tokens, error) {
	if m.StaticToken != "" {
		return Tokens{}, errStaticToken
	}
	var device deviceCode
	_, err := m.postForm(ctx, m.endpoint("devicecode"), url.Values{
		"client_id": {m.ClientID}, "scope": {m.Scopes},
	}, &device)
	if err != nil {
		return Tokens{}, err
	}
	if device.DeviceCode == "" {
		return Tokens{}, oauthFailure(device.OAuthError)
	}
	if device.Message != "" {
		fmt.Fprintln(messages, device.Message)
	} else {
		fmt.Fprintf(messages, "Open %s and enter %s\n", device.VerificationURI, device.UserCode)
	}
	interval := time.Duration(device.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	deadline := m.Now().Add(time.Duration(device.ExpiresIn) * time.Second)
	for m.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return Tokens{}, ctx.Err()
		case <-time.After(interval):
		}
		var result struct {
			Tokens
			OAuthError
		}
		_, err := m.postForm(ctx, m.endpoint("token"), url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":  {m.ClientID}, "device_code": {device.DeviceCode},
		}, &result)
		if err != nil {
			return Tokens{}, err
		}
		switch result.ErrorCode {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			continue
		case "":
			if err := m.Save(result.Tokens); err != nil {
				return Tokens{}, err
			}
			return result.Tokens, nil
		default:
			return Tokens{}, oauthFailure(result.OAuthError)
		}
	}
	return Tokens{}, errors.New("device login expired; run `ows auth login` again")
}

func (m *Manager) AccessToken(ctx context.Context) (string, error) {
	if m.StaticToken != "" {
		return m.StaticToken, nil
	}
	tokens, err := m.Load()
	if err != nil {
		return "", err
	}
	if tokens.AccessToken != "" && m.Now().Unix() < tokens.SavedAt+tokens.ExpiresIn-120 {
		return tokens.AccessToken, nil
	}
	if tokens.RefreshToken == "" {
		return "", errors.New("not authenticated; run `ows auth login`")
	}
	var result struct {
		Tokens
		OAuthError
	}
	_, err = m.postForm(ctx, m.endpoint("token"), url.Values{
		"client_id": {m.ClientID}, "grant_type": {"refresh_token"},
		"refresh_token": {tokens.RefreshToken}, "scope": {m.Scopes},
	}, &result)
	if err != nil {
		return "", err
	}
	if result.ErrorCode != "" {
		return "", oauthFailure(result.OAuthError)
	}
	if result.RefreshToken == "" {
		result.RefreshToken = tokens.RefreshToken
	}
	if err := m.Save(result.Tokens); err != nil {
		return "", err
	}
	return result.AccessToken, nil
}

func (m *Manager) Logout() (bool, error) {
	if m.StaticToken != "" {
		return false, errStaticToken
	}
	err := os.Remove(m.CachePath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func oauthFailure(e OAuthError) error {
	if e.ErrorDescription != "" {
		return errors.New(e.ErrorDescription)
	}
	if e.ErrorCode != "" {
		return errors.New(e.ErrorCode)
	}
	return errors.New("unknown OAuth error")
}

func Status(m *Manager) map[string]any {
	if m.StaticToken != "" {
		return map[string]any{"authenticated": true, "mode": "access_token"}
	}
	tokens, _ := m.Load()
	return map[string]any{
		"authenticated": tokens.RefreshToken != "", "client_id": m.ClientID,
		"tenant": m.Tenant, "scope": tokens.Scope, "token_cache": m.CachePath,
	}
}

func ParseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds < 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}
