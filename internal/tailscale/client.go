package tailscale

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const DefaultBaseURL = "https://api.tailscale.com"

// Client interacts with the official Tailscale v2 OAuth & device APIs.
type Client struct {
	baseURL      string
	tailnet      string
	clientID     string
	clientSecret string
	httpClient   *http.Client
	nowFn        func() time.Time

	mu          sync.Mutex
	cachedToken string
	tokenExpiry time.Time
}

// Option customizes a Tailscale Client.
type Option func(*Client)

// WithBaseURL overrides the Tailscale API host (useful for unit tests).
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithHTTPClient overrides the HTTP client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// NewClient creates a Tailscale OAuth v2 API client.
func NewClient(tailnet, clientID, clientSecret string, opts ...Option) *Client {
	if strings.TrimSpace(tailnet) == "" {
		tailnet = "-"
	}
	c := &Client{
		baseURL:      DefaultBaseURL,
		tailnet:      strings.TrimSpace(tailnet),
		clientID:     strings.TrimSpace(clientID),
		clientSecret: strings.TrimSpace(clientSecret),
		httpClient:   &http.Client{Timeout: 20 * time.Second},
		nowFn:        time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Configured reports whether OAuth client credentials are present.
func (c *Client) Configured() bool {
	return c != nil && c.clientID != "" && c.clientSecret != ""
}

// MintKeyRequest configures a short-lived, one-time preauthorized auth key.
type MintKeyRequest struct {
	Description   string   `json:"description"`
	Tags          []string `json:"tags"`
	ExpirySeconds int      `json:"expiry_seconds"`
	Reusable      bool     `json:"reusable"`
	Ephemeral     bool     `json:"ephemeral"`
	Preauthorized bool     `json:"preauthorized"`
}

// MintedKey holds an ephemeral auth key minted by Tailscale (Key is redacted on MarshalJSON).
type MintedKey struct {
	ID        string   `json:"id"`
	Key       string   `json:"-"`
	Created   string   `json:"created"`
	Expires   string   `json:"expires"`
	Tags      []string `json:"tags,omitempty"`
	Ephemeral bool     `json:"ephemeral"`
}

// Device captures a device entry from GET /api/v2/tailnet/{tailnet}/devices.
type Device struct {
	ID            string   `json:"id"`
	NodeID        string   `json:"nodeId"`
	Name          string   `json:"name"`
	Hostname      string   `json:"hostname"`
	Addresses     []string `json:"addresses"`
	Tags          []string `json:"tags"`
	Authorized    bool     `json:"authorized"`
	IsEphemeral   bool     `json:"isEphemeral"`
	ConnectedToCP bool     `json:"connectedToControl"`
	LastSeen      string   `json:"lastSeen"`
	ClientVersion string   `json:"clientVersion"`
	OS            string   `json:"os"`
}

// PrimaryIPv4 returns the device's first 100.x IPv4 address.
func (d Device) PrimaryIPv4() string {
	for _, addr := range d.Addresses {
		if !strings.Contains(addr, ":") {
			return addr
		}
	}
	return ""
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	if !c.Configured() {
		return "", fmt.Errorf("tailscale: OAuth client credentials are empty")
	}
	c.mu.Lock()
	if c.cachedToken != "" && c.nowFn().Add(30*time.Second).Before(c.tokenExpiry) {
		tok := c.cachedToken
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	form := url.Values{}
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v2/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("tailscale oauth/token: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tailscale oauth/token http=%d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return "", err
	}
	if tokResp.AccessToken == "" {
		return "", fmt.Errorf("tailscale oauth/token returned empty access_token")
	}
	ttl := time.Duration(tokResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 55 * time.Minute
	}

	c.mu.Lock()
	c.cachedToken = tokResp.AccessToken
	c.tokenExpiry = c.nowFn().Add(ttl)
	c.mu.Unlock()
	return tokResp.AccessToken, nil
}

func (c *Client) doAuthedJSON(ctx context.Context, method, path string, reqBody, dst any) error {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	var reader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("tailscale %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("tailscale %s %s http=%d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dst != nil && len(bytes.TrimSpace(body)) > 0 {
		return json.Unmarshal(body, dst)
	}
	return nil
}

// MintAuthKey creates a one-time, preauthorized ephemeral auth key matching INFRA-ADR-0006.
func (c *Client) MintAuthKey(ctx context.Context, req MintKeyRequest) (MintedKey, error) {
	if req.ExpirySeconds <= 0 {
		req.ExpirySeconds = 600
	}
	if req.Description == "" {
		req.Description = "gpufleet container auto-join"
	}
	payload := map[string]any{
		"keyType":     "auth",
		"description": req.Description,
		"capabilities": map[string]any{
			"devices": map[string]any{
				"create": map[string]any{
					"reusable":      req.Reusable,
					"ephemeral":     req.Ephemeral,
					"preauthorized": req.Preauthorized,
					"tags":          req.Tags,
				},
			},
		},
		"expirySeconds": req.ExpirySeconds,
	}
	var raw struct {
		ID      string `json:"id"`
		Key     string `json:"key"`
		Created string `json:"created"`
		Expires string `json:"expires"`
	}
	path := fmt.Sprintf("/api/v2/tailnet/%s/keys", url.PathEscape(c.tailnet))
	if err := c.doAuthedJSON(ctx, http.MethodPost, path, payload, &raw); err != nil {
		return MintedKey{}, err
	}
	return MintedKey{
		ID:        raw.ID,
		Key:       raw.Key,
		Created:   raw.Created,
		Expires:   raw.Expires,
		Tags:      req.Tags,
		Ephemeral: req.Ephemeral,
	}, nil
}

// ListDevices lists all devices registered in the tailnet.
func (c *Client) ListDevices(ctx context.Context) ([]Device, error) {
	var resp struct {
		Devices []Device `json:"devices"`
	}
	path := fmt.Sprintf("/api/v2/tailnet/%s/devices", url.PathEscape(c.tailnet))
	if err := c.doAuthedJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Devices == nil {
		return []Device{}, nil
	}
	for i := range resp.Devices {
		if resp.Devices[i].Addresses == nil {
			resp.Devices[i].Addresses = []string{}
		}
		if resp.Devices[i].Tags == nil {
			resp.Devices[i].Tags = []string{}
		}
	}
	return resp.Devices, nil
}

// DeleteDevice removes a device from the tailnet during clean node teardown.
func (c *Client) DeleteDevice(ctx context.Context, deviceID string) error {
	if strings.TrimSpace(deviceID) == "" {
		return fmt.Errorf("tailscale delete device: deviceID is required")
	}
	path := fmt.Sprintf("/api/v2/device/%s", url.PathEscape(deviceID))
	return c.doAuthedJSON(ctx, http.MethodDelete, path, nil, nil)
}
