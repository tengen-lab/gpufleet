package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// EmailMessage represents a transactional login email.
type EmailMessage struct {
	To      string
	Subject string
	Text    string
	HTML    string
}

// Mailer sends transactional verification emails (Resend or test doubles).
type Mailer interface {
	Configured() bool
	Send(ctx context.Context, msg EmailMessage) error
}

// ResendMailer sends login OTP codes and magic links via https://api.resend.com/emails.
type ResendMailer struct {
	apiKey     string
	from       string
	baseURL    string
	httpClient *http.Client
}

// ResendOption configures a ResendMailer.
type ResendOption func(*ResendMailer)

// WithResendBaseURL overrides the Resend API root (useful for httptest mocks).
func WithResendBaseURL(u string) ResendOption {
	return func(r *ResendMailer) {
		if strings.TrimSpace(u) != "" {
			r.baseURL = strings.TrimRight(u, "/")
		}
	}
}

// WithResendHTTPClient overrides the HTTP client used for Resend API calls.
func WithResendHTTPClient(c *http.Client) ResendOption {
	return func(r *ResendMailer) {
		if c != nil {
			r.httpClient = c
		}
	}
}

// NewResendMailer creates a Resend HTTP v1 mailer.
func NewResendMailer(apiKey, from string, opts ...ResendOption) *ResendMailer {
	if strings.TrimSpace(from) == "" {
		from = "GPUFleet <noreply@notifications.atoma.one>"
	}
	m := &ResendMailer{
		apiKey:     strings.TrimSpace(apiKey),
		from:       strings.TrimSpace(from),
		baseURL:    "https://api.resend.com",
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// Configured reports whether a Resend API key is loaded.
func (r *ResendMailer) Configured() bool {
	return r != nil && r.apiKey != ""
}

// Send dispatches an email through Resend's POST /emails endpoint.
func (r *ResendMailer) Send(ctx context.Context, msg EmailMessage) error {
	if !r.Configured() {
		return fmt.Errorf("resend: API key not configured")
	}
	payload := map[string]any{
		"from":    r.from,
		"to":      []string{msg.To},
		"subject": msg.Subject,
		"text":    msg.Text,
	}
	if msg.HTML != "" {
		payload["html"] = msg.HTML
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/emails", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("resend POST /emails: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("resend HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
