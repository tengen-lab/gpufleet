package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestResendMailerPayloadAndError(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	statusToReturn := http.StatusOK

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/emails" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(statusToReturn)
		_, _ = w.Write([]byte(`{"id":"email_123"}`))
	}))
	defer ts.Close()

	m := NewResendMailer("re_test_key_123", "GPUFleet <noreply@notifications.atoma.one>", WithResendBaseURL(ts.URL))
	err := m.Send(context.Background(), EmailMessage{
		To:      "ops@example.com",
		Subject: "Test OTP",
		Text:    "Code 123456",
		HTML:    "<b>123456</b>",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotAuth != "Bearer re_test_key_123" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if gotBody["from"] != "GPUFleet <noreply@notifications.atoma.one>" {
		t.Fatalf("unexpected from: %#v", gotBody)
	}

	statusToReturn = http.StatusTooManyRequests
	err = m.Send(context.Background(), EmailMessage{To: "ops@example.com", Subject: "Retry", Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("expected HTTP 429 error, got %v", err)
	}
}

type fakeMailer struct {
	sent []EmailMessage
}

func (f *fakeMailer) Configured() bool { return true }
func (f *fakeMailer) Send(_ context.Context, msg EmailMessage) error {
	f.sent = append(f.sent, msg)
	return nil
}

func TestOTPAndMagicLinkFirstUserBootstrapAndAllowlist(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	fm := &fakeMailer{}
	statePath := t.TempDir() + "/auth.state.json"

	mgr, err := NewManager(ManagerConfig{
		Enabled:    true,
		StatePath:  statePath,
		Secret:     "unit-test-secret-key-32-chars-minimum",
		PublicURL:  "https://fleet.example.com",
		SessionTTL: 24 * time.Hour,
		CodeTTL:    10 * time.Minute,
		Cooldown:   60 * time.Second,
		Mailer:     fm,
		NowFunc:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// First operator bootstraps automatically.
	res, err := mgr.SendCode(context.Background(), "Admin@Example.com")
	if err != nil || !res.OK || res.DemoCode != "" {
		t.Fatalf("SendCode failed: res=%+v err=%v", res, err)
	}
	if len(fm.sent) != 1 || fm.sent[0].To != "admin@example.com" {
		t.Fatalf("expected normalized email sent once: %+v", fm.sent)
	}

	// Immediate resend blocked by cooldown.
	if _, err := mgr.SendCode(context.Background(), "admin@example.com"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}

	otpRe := regexp.MustCompile(`验证码 (\d{6})`)
	otp := otpRe.FindStringSubmatch(fm.sent[0].Subject)[1]

	// Wrong code rejected; right code mints session.
	if _, _, err := mgr.VerifyCode("admin@example.com", "000000"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("expected ErrInvalidChallenge for bad code, got %v", err)
	}
	st, tok, err := mgr.VerifyCode("admin@example.com", otp)
	if err != nil || !st.Authenticated || st.User == nil || st.User.Email != "admin@example.com" || tok == "" {
		t.Fatalf("VerifyCode failed: st=%+v err=%v", st, err)
	}

	// Subsequent unknown outsider is rejected after first user registered.
	if _, err := mgr.SendCode(context.Background(), "stranger@example.com"); !errors.Is(err, ErrEmailNotAllowed) {
		t.Fatalf("expected outsider rejected, got %v", err)
	}

	// Cooldown elapsed -> test magic link flow.
	now = now.Add(2 * time.Minute)
	if _, err := mgr.SendCode(context.Background(), "admin@example.com"); err != nil {
		t.Fatalf("second SendCode: %v", err)
	}
	magicRe := regexp.MustCompile(`verify\?token=([a-f0-9]+)`)
	magicTok := magicRe.FindStringSubmatch(fm.sent[1].Text)[1]
	st2, tok2, err := mgr.VerifyMagicToken(magicTok)
	if err != nil || !st2.Authenticated || tok2 == "" {
		t.Fatalf("VerifyMagicToken failed: st=%+v err=%v", st2, err)
	}
}

func TestExpiredSessionDetectionAndSlidingRenewal(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	mgr, err := NewManager(ManagerConfig{
		Enabled:       true,
		DemoMode:      true,
		Secret:        "unit-test-secret-key-32-chars-minimum",
		AllowedEmails: []string{"ops@tengen.test"},
		SessionTTL:    100 * time.Hour,
		NowFunc:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := mgr.SendCode(context.Background(), "ops@tengen.test")
	if err != nil || res.DemoCode == "" {
		t.Fatalf("expected DemoCode in demo mode without mailer: %+v err=%v", res, err)
	}
	_, tok, err := mgr.VerifyCode("ops@tengen.test", res.DemoCode)
	if err != nil {
		t.Fatal(err)
	}

	// Advance 30 hours (>= 25% of 100h TTL) -> silent sliding renewal.
	now = now.Add(30 * time.Hour)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: tok})
	st := mgr.CheckRequest(req)
	if !st.Authenticated || st.SessionExpired || st.RefreshedToken == "" {
		t.Fatalf("expected authenticated + silent RefreshedToken, got %+v", st)
	}

	// Advance past renewed expiry (101h from renewal) -> exact expired email preserved for in-place modal!
	now = now.Add(101 * time.Hour)
	reqExp := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	reqExp.AddCookie(&http.Cookie{Name: SessionCookieName, Value: st.RefreshedToken})
	stExp := mgr.CheckRequest(reqExp)
	if stExp.Authenticated || !stExp.SessionExpired || stExp.ExpiredEmail != "ops@tengen.test" {
		t.Fatalf("expected SessionExpired=true with ExpiredEmail, got %+v", stExp)
	}

	// Forged cookie must NOT trigger SessionExpired.
	reqBad := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	reqBad.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "bogus.signature"})
	stBad := mgr.CheckRequest(reqBad)
	if stBad.Authenticated || stBad.SessionExpired {
		t.Fatalf("forged token must not be marked SessionExpired: %+v", stBad)
	}
}

func TestAPIKeysManagedPersistenceScopesExpiryAndRevoke(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	statePath := t.TempDir() + "/auth.state.json"

	mgr, err := NewManager(ManagerConfig{
		Enabled:   true,
		StatePath: statePath,
		Secret:    "unit-test-secret-key-32-chars-minimum",
		StaticAPIKeys: []StaticKeySpec{
			{Name: "ci-ro", Token: "env_readonly_tok_123", Scope: ScopeRead},
		},
		NowFunc: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mint managed keys with both full and expiring read scopes.
	fullRes, err := mgr.CreateAPIKey(CreateAPIKeyRequest{Name: "claude-code", Scope: ScopeFull}, "admin@tengen.test")
	if err != nil {
		t.Fatalf("CreateAPIKey full: %v", err)
	}
	if !strings.HasPrefix(fullRes.Token, "gpf_") || fullRes.Key.Scope != ScopeFull || fullRes.Key.Source != "managed" {
		t.Fatalf("unexpected fullRes: %+v", fullRes)
	}

	roRes, err := mgr.CreateAPIKey(CreateAPIKeyRequest{Name: "monitor-bot", Scope: ScopeRead, TTLDays: 1}, "admin@tengen.test")
	if err != nil {
		t.Fatalf("CreateAPIKey read: %v", err)
	}

	// Persisted auth state must never store plaintext tokens.
	stateBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateBytes), fullRes.Token) || strings.Contains(string(stateBytes), roRes.Token) || strings.Contains(string(stateBytes), "env_readonly_tok_123") {
		t.Fatalf("plaintext API token leaked in %s", statePath)
	}

	// Reload manager from disk and verify keys survive restart.
	mgr2, err := NewManager(ManagerConfig{
		Enabled:   true,
		StatePath: statePath,
		Secret:    "unit-test-secret-key-32-chars-minimum",
		StaticAPIKeys: []StaticKeySpec{
			{Name: "ci-ro", Token: "env_readonly_tok_123", Scope: ScopeRead},
		},
		NowFunc: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Check X-API-Key static read key.
	reqEnv := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	reqEnv.Header.Set("X-API-Key", "env_readonly_tok_123")
	stEnv := mgr2.CheckRequest(reqEnv)
	if !stEnv.Authenticated || stEnv.AuthMethod != "api_key" || stEnv.Scope != ScopeRead {
		t.Fatalf("expected static env key authenticated read scope, got %+v", stEnv)
	}

	// Static key cannot be revoked via API.
	if err := mgr2.RevokeAPIKey(stEnv.KeyID); !errors.Is(err, ErrStaticKeyImmutable) {
		t.Fatalf("expected ErrStaticKeyImmutable, got %v", err)
	}

	// Check Bearer managed full key even if an expired browser cookie is also present.
	reqFull := httptest.NewRequest(http.MethodPost, "/api/v1/reconcile", nil)
	reqFull.Header.Set("Authorization", "Bearer "+fullRes.Token)
	reqFull.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "bogus.cookie"})
	stFull := mgr2.CheckRequest(reqFull)
	if !stFull.Authenticated || stFull.Scope != ScopeFull || stFull.SessionExpired {
		t.Fatalf("expected full API key authenticated, got %+v", stFull)
	}

	// Expire the 1-day read key -> rejected cleanly without triggering browser SessionExpired.
	now = now.Add(25 * time.Hour)
	reqExp := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	reqExp.Header.Set("Authorization", "Bearer "+roRes.Token)
	stExp := mgr2.CheckRequest(reqExp)
	if stExp.Authenticated || stExp.SessionExpired {
		t.Fatalf("expired API key must be unauthenticated without SessionExpired: %+v", stExp)
	}

	// Revoke full key -> rejected cleanly and omitted from ListAPIKeys.
	if err := mgr2.RevokeAPIKey(fullRes.Key.ID); err != nil {
		t.Fatalf("RevokeAPIKey: %v", err)
	}
	stRevoked := mgr2.CheckRequest(reqFull)
	if stRevoked.Authenticated || stRevoked.SessionExpired {
		t.Fatalf("revoked API key must fail without SessionExpired: %+v", stRevoked)
	}
	keys := mgr2.ListAPIKeys()
	if len(keys) != 1 || keys[0].Source != "env" {
		t.Fatalf("expected only static env key left, got %+v", keys)
	}
}
