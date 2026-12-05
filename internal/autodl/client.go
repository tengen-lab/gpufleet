package autodl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client calls AutoDL's official Developer API (`https://api.autodl.com`).
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// Option customizes an AutoDL Client.
type Option func(*Client)

// WithBaseURL overrides the default `https://api.autodl.com` endpoint (useful for tests).
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithHTTPClient injects a custom *http.Client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// NewClient constructs an AutoDL OpenAPI client using the developer token.
func NewClient(token string, opts ...Option) *Client {
	c := &Client{
		baseURL: DefaultBaseURL,
		token:   strings.TrimSpace(token),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Configured reports whether a non-empty developer token is available.
func (c *Client) Configured() bool {
	return c != nil && c.token != ""
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, reqBody any, dst any) error {
	if !c.Configured() {
		return fmt.Errorf("autodl: developer token is empty")
	}
	fullURL := c.baseURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}

	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("autodl marshal %s %s: %w", method, path, err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return fmt.Errorf("autodl build request %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("autodl request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("autodl read %s %s: %w", method, path, err)
	}

	var env apiEnvelope
	if err := json.Unmarshal(respBytes, &env); err != nil {
		return fmt.Errorf("autodl decode %s %s (http=%d): %w; body=%s", method, path, resp.StatusCode, err, strings.TrimSpace(string(respBytes)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || (env.Code != "" && env.Code != "Success") {
		code := env.Code
		if code == "" {
			code = http.StatusText(resp.StatusCode)
		}
		return classifyAPIError(resp.StatusCode, code, env.Msg, env.RequestID)
	}

	if dst != nil && len(bytes.TrimSpace(env.Data)) > 0 && !bytes.Equal(bytes.TrimSpace(env.Data), []byte("null")) {
		if err := json.Unmarshal(env.Data, dst); err != nil {
			return fmt.Errorf("autodl decode data %s %s: %w", method, path, err)
		}
	}
	return nil
}

// GetWalletBalance fetches account cash, blocked assets, and voucher balances in milli-yuan.
func (c *Client) GetWalletBalance(ctx context.Context) (WalletBalance, error) {
	var bal WalletBalance
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/wallet/balance", nil, struct{}{}, &bal)
	return bal, err
}

// SetExclusiveNFSMount toggles dedicated NFS (`mountable=1`) vs standard file storage (`mountable=-1`).
func (c *Client) SetExclusiveNFSMount(ctx context.Context, dataCenter string, mountable int) error {
	if mountable != 1 && mountable != -1 {
		return fmt.Errorf("autodl exclusive_nfs mountable must be 1 or -1, got %d", mountable)
	}
	body := map[string]any{
		"data_center": strings.TrimSpace(dataCenter),
		"mountable":   mountable,
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/dev/exclusive_nfs/mount", nil, body, nil)
}
