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

const defaultScopes = "openid profile offline_access User.Read Mail.ReadWrite Mail.Send Files.ReadWrite"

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
	ClientID       string
	Tenant         string
	Scopes         string
	ExplicitScopes bool
	CachePath      string
	HTTP           *http.Client
	Now            func() time.Time
	// ExternalToken, when set, is sent as the bearer token as-is and ows does
	// no OAuth itself: no device login, refresh, or token cache. Used when a
	// credential proxy (e.g. Agent Vault) swaps a placeholder for a real token.
	ExternalToken string
}

var errExternalToken = errors.New("OWS_ACCESS_TOKEN is set: tokens are managed outside ows (e.g. by a credential proxy); unset it to use ows's own login")

func New() (*Manager, error) {
	if token := strings.TrimSpace(os.Getenv("OWS_ACCESS_TOKEN")); token != "" {
		return &Manager{ExternalToken: token, Now: time.Now}, nil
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
	explicitScopes := scopes != ""
	if !explicitScopes {
		scopes = defaultScopes
	}
	return &Manager{
		ClientID: clientID, Tenant: tenant, Scopes: scopes, ExplicitScopes: explicitScopes,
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

func (m *Manager) Login(ctx context.Context, messages io.Writer) (Tokens, error) {
	if m.ExternalToken != "" {
		return Tokens{}, errExternalToken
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
	if m.ExternalToken != "" {
		return m.ExternalToken, nil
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
	refreshScope := m.refreshScopes(tokens.Scope)
	_, err = m.postForm(ctx, m.endpoint("token"), url.Values{
		"client_id": {m.ClientID}, "grant_type": {"refresh_token"},
		"refresh_token": {tokens.RefreshToken}, "scope": {refreshScope},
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
	if result.Scope == "" {
		if m.ExplicitScopes || tokens.Scope == "" {
			result.Scope = refreshScope
		} else {
			result.Scope = tokens.Scope
		}
	}
	if err := m.Save(result.Tokens); err != nil {
		return "", err
	}
	return result.AccessToken, nil
}

func (m *Manager) Logout() (bool, error) {
	if m.ExternalToken != "" {
		return false, errExternalToken
	}
	err := os.Remove(m.CachePath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (m *Manager) refreshScopes(cachedScope string) string {
	if m.ExplicitScopes {
		return m.Scopes
	}
	granted := strings.Fields(cachedScope)
	if len(granted) == 0 {
		return m.Scopes
	}
	hasOffline := false
	for _, s := range granted {
		if s == "offline_access" {
			hasOffline = true
			break
		}
	}
	if !hasOffline {
		granted = append(granted, "offline_access")
	}
	return strings.Join(granted, " ")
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
	if m.ExternalToken != "" {
		return map[string]any{"authenticated": true, "mode": "external_access_token"}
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
