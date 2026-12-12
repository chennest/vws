// Package api is a minimal Bitwarden/Vaultwarden client-API client:
// OAuth2 client-credentials login, token refresh, and sync.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	userAgent      = "vws/0.1.0"
	deviceType     = "14" // CLI
	deviceIdent    = "vws"
	deviceName     = "vws (Vaultwarden secrets CLI)"
	maxBodyBytes   = 16 << 20 // 16 MiB, guards against a hostile server
	timeoutTotal   = 60 * time.Second
	timeoutConnect = 15 * time.Second
)

// TokenResponse is the OAuth2 token payload.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

// Profile is the subset of /api/sync's profile we need.
type Profile struct {
	ID         string `json:"id"`
	Email      string `json:"email"`
	Key        string `json:"key"` // encrypted user symmetric key ("2.<iv>.<ct>.<mac>")
	PrivateKey string `json:"privateKey"`
}

// PreloginResponse is POST /identity/accounts/prelogin.
type PreloginResponse struct {
	KdfTypeRaw      int   `json:"kdfType"`
	KdfAlias        int   `json:"kdf"` // Vaultwarden legacy name
	KdfIterations   int   `json:"kdfIterations"`
	KdfMemory       *int  `json:"kdfMemory"`
	KdfParallelism  *int  `json:"kdfParallelism"`
}

// Cipher is one vault item.
type Cipher struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organizationId"` // "" for personal items
	Type           int    `json:"type"`           // 1 login, 2 note, 3 card, 4 identity
	Key            string `json:"key"`            // optional per-cipher symmetric key (encrypted with user key)
	Name           string `json:"name"`           // encrypted
	Notes          string `json:"notes"`          // encrypted
	Login          *struct {
		Username string `json:"username"` // encrypted
		Password string `json:"password"` // encrypted
		TOTP     string `json:"totp"`
		Uris     []struct {
			Uri string `json:"uri"` // encrypted
		} `json:"uris"`
	} `json:"login"`
	Fields []struct {
		Name  string `json:"name"`  // encrypted
		Value string `json:"value"` // encrypted
		Type  int    `json:"type"`  // 0 text, 1 hidden, 2 linked
	} `json:"fields"`
	RevisionDate string `json:"revisionDate"`
}

// SyncResponse is the subset of /api/sync we need.
type SyncResponse struct {
	Profile Profile   `json:"profile"`
	Ciphers []Cipher  `json:"ciphers"`
	Folders []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"folders"`
}

// Client talks to one Vaultwarden server.
type Client struct {
	BaseURL string
	Token   string
	http    *http.Client
}

// New validates the server URL scheme and builds a client. HTTP is rejected
// unless the URL is explicitly flagged allowed, mirroring vaultwarden-cli's
// anti-downgrade stance.
func New(baseURL string, allowInsecureHTTP bool) (*Client, error) {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return nil, fmt.Errorf("invalid server URL %q: must start with https:// or http://", baseURL)
	}
	if strings.HasPrefix(u, "http://") && !allowInsecureHTTP {
		return nil, fmt.Errorf("insecure http:// server rejected (use --allow-insecure-http to override)")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("invalid server URL %q", baseURL)
	}
	expectedHost := parsed.Host
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: timeoutConnect}).DialContext
	return &Client{
		BaseURL: u,
		http: &http.Client{
			Timeout:   timeoutTotal,
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return fmt.Errorf("stopped after 10 redirects")
				}
				if !allowInsecureHTTP && req.URL.Scheme != "https" {
					return fmt.Errorf("refusing redirect to insecure URL %s", req.URL.Scheme+"://"+req.URL.Host)
				}
				if !strings.EqualFold(req.URL.Host, expectedHost) {
					return fmt.Errorf("refusing cross-host redirect to %s", req.URL.Host)
				}
				return nil
			},
		},
	}, nil
}

// Login performs the OAuth2 client-credentials token request.
func (c *Client) Login(clientID, clientSecret string) (*TokenResponse, error) {
	form := url.Values{
		"grant_type":      {"client_credentials"},
		"scope":           {"api"},
		"client_id":       {clientID},
		"client_secret":   {clientSecret},
		"deviceType":      {deviceType},
		"deviceIdentifier": {deviceIdent},
		"deviceName":      {deviceName},
	}
	return c.token(form)
}

// Refresh exchanges a refresh token for a new access token.
func (c *Client) Refresh(refreshToken string) (*TokenResponse, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}
	return c.token(form)
}

func (c *Client) token(form url.Values) (*TokenResponse, error) {
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+"/identity/connect/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Bitwarden-Client-Version", "2026.11.0")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: token endpoint returned %s: %s", ErrInvalidCredentials, resp.Status, snippet(body))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token endpoint returned %s: %s", resp.Status, snippet(body))
	}
	var tr TokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, fmt.Errorf("parse token response: %w", err)
	}
	if tr.AccessToken == "" {
		return nil, fmt.Errorf("token response contained no access_token")
	}
	return &tr, nil
}

// Prelogin fetches KDF parameters for an email address.
func (c *Client) Prelogin(email string) (*PreloginResponse, error) {
	payload, _ := json.Marshal(map[string]string{"email": email})
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+"/identity/accounts/prelogin", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prelogin returned %s: %s", resp.Status, snippet(body))
	}
	var pr PreloginResponse
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, fmt.Errorf("parse prelogin response: %w", err)
	}
	return &pr, nil
}

// Sync fetches the vault (profile + ciphers).
func (c *Client) Sync() (*SyncResponse, error) {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+"/api/sync?excludeDomains=true", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sync returned %s: %s", resp.Status, snippet(body))
	}
	var sr SyncResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		return nil, fmt.Errorf("parse sync response: %w", err)
	}
	if sr.Profile.Key == "" {
		return nil, fmt.Errorf("sync response has no profile key; cannot derive vault keys")
	}
	return &sr, nil
}

// ErrUnauthorized signals the access token was rejected (caller should
// refresh or re-login).
var ErrUnauthorized = fmt.Errorf("unauthorized (token expired or revoked)")

// ErrInvalidCredentials signals the token endpoint rejected client_id/secret
// or refresh_token (HTTP 400/401).
var ErrInvalidCredentials = fmt.Errorf("invalid credentials")

func readBounded(resp *http.Response) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBodyBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxBodyBytes)
	}
	return b, nil
}

// Never include more than 4 KiB of an error body in an error message.
func snippet(body []byte) string {
	const limit = 4096
	if len(body) > limit {
		body = body[:limit]
	}
	return strings.TrimSpace(string(body))
}
