package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const SessionCookieName = "gpufleet_session"

var (
	ErrEmailNotAllowed  = errors.New("auth: email is not in allowed_emails list")
	ErrRateLimited      = errors.New("auth: verification code recently sent; please wait")
	ErrInvalidChallenge = errors.New("auth: invalid or expired verification code")
	ErrMailerUnavail    = errors.New("auth: email delivery requires RESEND_API_KEY (or --demo)")
)

// User represents an authenticated control-plane operator.
type User struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

// SessionStatus backs GET /api/v1/auth/session and middleware checks.
type SessionStatus struct {
	Authenticated    bool   `json:"authenticated"`
	AuthRequired     bool   `json:"auth_required"`
	AuthMethod       string `json:"auth_method,omitempty"`
	Scope            string `json:"scope,omitempty"`
	KeyID            string `json:"key_id,omitempty"`
	SessionExpired   bool   `json:"session_expired"`
	ExpiredEmail     string `json:"expired_email,omitempty"`
	User             *User  `json:"user"`
	ExpiresAt        string `json:"expires_at,omitempty"`
	ResendConfigured bool   `json:"resend_configured"`
	DemoMode         bool   `json:"demo_mode"`
	RefreshedToken   string `json:"-"`
}

// SendCodeResult reports OTP delivery metadata (and DemoCode only in demo mode without Resend).
type SendCodeResult struct {
	OK           bool   `json:"ok"`
	ExpiresInSec int    `json:"expires_in_sec"`
	CooldownSec  int    `json:"cooldown_sec"`
	DemoCode     string `json:"demo_code,omitempty"`
}

type emailChallenge struct {
	Email          string
	CodeHash       string
	MagicTokenHash string
	SentAt         time.Time
	ExpiresAt      time.Time
	Attempts       int
}

type sessionRecord struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Revoked   bool      `json:"revoked,omitempty"`
}

type tokenClaims struct {
	SID   string `json:"sid"`
	Email string `json:"email"`
	Role  string `json:"role"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
}

type persistedAuthState struct {
	SecretHex        string                   `json:"secret_hex"`
	RegisteredEmails []string                 `json:"registered_emails"`
	Sessions         map[string]sessionRecord `json:"sessions"`
	APIKeys          map[string]apiKeyRecord  `json:"api_keys,omitempty"`
}

// ManagerConfig initializes an email OTP + sliding-cookie + API key Manager.
type ManagerConfig struct {
	Enabled       bool
	DemoMode      bool
	StatePath     string
	Secret        string
	PublicURL     string
	AllowedEmails []string
	StaticAPIKeys []StaticKeySpec
	SessionTTL    time.Duration
	CodeTTL       time.Duration
	Cooldown      time.Duration
	Mailer        Mailer
	NowFunc       func() time.Time
}

// Manager coordinates passwordless Resend OTP, magic links, HMAC cookies, in-place renewal, and agent API keys.
type Manager struct {
	enabled    bool
	demoMode   bool
	statePath  string
	publicURL  string
	sessionTTL time.Duration
	codeTTL    time.Duration
	cooldown   time.Duration
	mailer     Mailer
	nowFn      func() time.Time

	mu               sync.Mutex
	secret           []byte
	allowedEmails    map[string]bool
	registeredEmails map[string]bool
	sessions         map[string]sessionRecord
	apiKeys          map[string]apiKeyRecord
	staticKeys       []staticKeyRecord
	challenges       map[string]*emailChallenge
	magicIndex       map[string]string // magicHash -> normalized email
	stateModTime     time.Time
	stateSize        int64
}

// NewManager initializes an authentication Manager, loading persisted sessions/HMAC secret if available.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 720 * time.Hour // 30 days
	}
	if cfg.CodeTTL <= 0 {
		cfg.CodeTTL = 10 * time.Minute
	}
	if cfg.Cooldown < 0 {
		cfg.Cooldown = 0
	} else if cfg.Cooldown == 0 {
		cfg.Cooldown = 60 * time.Second
	}
	pubURL := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if pubURL == "" {
		pubURL = "http://127.0.0.1:8090"
	}

	m := &Manager{
		enabled:          cfg.Enabled,
		demoMode:         cfg.DemoMode,
		statePath:        strings.TrimSpace(cfg.StatePath),
		publicURL:        pubURL,
		sessionTTL:       cfg.SessionTTL,
		codeTTL:          cfg.CodeTTL,
		cooldown:         cfg.Cooldown,
		mailer:           cfg.Mailer,
		nowFn:            nowFn,
		allowedEmails:    make(map[string]bool),
		registeredEmails: make(map[string]bool),
		sessions:         make(map[string]sessionRecord),
		apiKeys:          make(map[string]apiKeyRecord),
		challenges:       make(map[string]*emailChallenge),
		magicIndex:       make(map[string]string),
	}
	for _, raw := range cfg.AllowedEmails {
		if e := normalizeEmail(raw); e != "" {
			m.allowedEmails[e] = true
		}
	}
	if err := m.registerStaticKeysLocked(cfg.StaticAPIKeys); err != nil {
		return nil, err
	}

	if m.statePath != "" && !m.demoMode {
		_ = m.loadLocked()
	}

	if strings.TrimSpace(cfg.Secret) != "" {
		sum := sha256.Sum256([]byte(cfg.Secret))
		m.secret = sum[:]
	} else if len(m.secret) == 0 {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("generate auth secret: %w", err)
		}
		m.secret = buf
		if m.statePath != "" && !m.demoMode {
			_ = m.saveLocked()
		}
	}

	return m, nil
}

// Enabled reports whether API authentication is enforced.
func (m *Manager) Enabled() bool {
	return m != nil && m.enabled
}

// PublicURL returns the base URL embedded in magic links.
func (m *Manager) PublicURL() string {
	return m.publicURL
}

// SendCode generates a 6-digit OTP + single-use magic link and dispatches it via Resend (or DemoCode in demo mode).
func (m *Manager) SendCode(ctx context.Context, rawEmail string) (SendCodeResult, error) {
	email := normalizeEmail(rawEmail)
	if !isValidEmail(email) {
		return SendCodeResult{}, fmt.Errorf("invalid email address")
	}

	now := m.nowFn()
	m.mu.Lock()
	m.syncFromDiskLocked()
	if !m.isEmailPermittedLocked(email) {
		m.mu.Unlock()
		return SendCodeResult{}, ErrEmailNotAllowed
	}
	if prev, exists := m.challenges[email]; exists && m.cooldown > 0 {
		elapsed := now.Sub(prev.SentAt)
		if elapsed < m.cooldown {
			rem := int((m.cooldown - elapsed).Seconds()) + 1
			m.mu.Unlock()
			return SendCodeResult{}, fmt.Errorf("%w (%ds)", ErrRateLimited, rem)
		}
	}

	otp, err := randomDigits(6)
	if err != nil {
		m.mu.Unlock()
		return SendCodeResult{}, err
	}
	magicRaw, err := randomTokenHex(24)
	if err != nil {
		m.mu.Unlock()
		return SendCodeResult{}, err
	}
	if old := m.challenges[email]; old != nil {
		delete(m.magicIndex, old.MagicTokenHash)
	}
	ch := &emailChallenge{
		Email:          email,
		CodeHash:       hashString(otp),
		MagicTokenHash: hashString(magicRaw),
		SentAt:         now,
		ExpiresAt:      now.Add(m.codeTTL),
	}
	m.challenges[email] = ch
	m.magicIndex[ch.MagicTokenHash] = email
	mailer := m.mailer
	demoMode := m.demoMode
	pubURL := m.publicURL
	m.mu.Unlock()

	if mailer != nil && mailer.Configured() {
		magicURL := pubURL + "/api/v1/auth/verify?token=" + magicRaw
		subject := fmt.Sprintf("[GPUFleet] 登录验证码 %s", otp)
		text := fmt.Sprintf(
			"您的 GPUFleet 登录验证码为：%s（10 分钟内有效）\n\n也可以直接点击一键登录链接：\n%s\n\n如非本人操作请忽略本邮件。",
			otp, magicURL,
		)
		htmlBody := fmt.Sprintf(
			"<div style=\"font-family:-apple-system,BlinkMacSystemFont,Segoe UI,sans-serif;max-width:480px;padding:20px;border:1px solid #e5e7eb;border-radius:8px\">"+
				"<p style=\"margin:0 0 12px;color:#111827;font-size:15px\">您的 <strong>GPUFleet</strong> 控制台登录验证码：</p>"+
				"<p style=\"margin:0 0 16px;font-family:monospace;font-size:28px;font-weight:700;letter-spacing:4px;color:#0f172a\">%s</p>"+
				"<p style=\"margin:0 0 16px;color:#475569;font-size:13px\">验证码 10 分钟内有效，或点击下方按钮直接完成登录 / 续期：</p>"+
				"<a href=\"%s\" style=\"display:inline-block;padding:10px 18px;background:#0f172a;color:#ffffff;text-decoration:none;border-radius:6px;font-size:14px\">一键登录 GPUFleet</a>"+
				"</div>",
			html.EscapeString(otp),
			html.EscapeString(magicURL),
		)
		if sendErr := mailer.Send(ctx, EmailMessage{
			To:      email,
			Subject: subject,
			Text:    text,
			HTML:    htmlBody,
		}); sendErr != nil {
			m.mu.Lock()
			delete(m.challenges, email)
			delete(m.magicIndex, ch.MagicTokenHash)
			m.mu.Unlock()
			return SendCodeResult{}, fmt.Errorf("send login email: %w", sendErr)
		}
		return SendCodeResult{
			OK:           true,
			ExpiresInSec: int(m.codeTTL.Seconds()),
			CooldownSec:  int(m.cooldown.Seconds()),
		}, nil
	}

	if demoMode {
		return SendCodeResult{
			OK:           true,
			ExpiresInSec: int(m.codeTTL.Seconds()),
			CooldownSec:  int(m.cooldown.Seconds()),
			DemoCode:     otp,
		}, nil
	}

	m.mu.Lock()
	delete(m.challenges, email)
	delete(m.magicIndex, ch.MagicTokenHash)
	m.mu.Unlock()
	return SendCodeResult{}, ErrMailerUnavail
}

// VerifyCode validates a 6-digit OTP and mints a new sliding session + signed token.
func (m *Manager) VerifyCode(rawEmail, rawCode string) (SessionStatus, string, error) {
	email := normalizeEmail(rawEmail)
	code := strings.TrimSpace(rawCode)
	if !isValidEmail(email) || code == "" {
		return SessionStatus{}, "", ErrInvalidChallenge
	}

	now := m.nowFn()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncFromDiskLocked()

	ch := m.challenges[email]
	if ch == nil || now.After(ch.ExpiresAt) {
		if ch != nil {
			delete(m.challenges, email)
			delete(m.magicIndex, ch.MagicTokenHash)
		}
		return SessionStatus{}, "", ErrInvalidChallenge
	}
	ch.Attempts++
	if ch.Attempts > 5 {
		delete(m.challenges, email)
		delete(m.magicIndex, ch.MagicTokenHash)
		return SessionStatus{}, "", ErrInvalidChallenge
	}

	gotHash := hashString(code)
	if subtle.ConstantTimeCompare([]byte(gotHash), []byte(ch.CodeHash)) != 1 {
		return SessionStatus{}, "", ErrInvalidChallenge
	}

	delete(m.challenges, email)
	delete(m.magicIndex, ch.MagicTokenHash)
	return m.issueSessionLocked(email, now)
}

// VerifyMagicToken validates a magic-link token clicked from the user's inbox.
func (m *Manager) VerifyMagicToken(rawToken string) (SessionStatus, string, error) {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return SessionStatus{}, "", ErrInvalidChallenge
	}
	tokHash := hashString(tok)
	now := m.nowFn()

	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncFromDiskLocked()

	email, ok := m.magicIndex[tokHash]
	if !ok {
		return SessionStatus{}, "", ErrInvalidChallenge
	}
	ch := m.challenges[email]
	if ch == nil || now.After(ch.ExpiresAt) || subtle.ConstantTimeCompare([]byte(tokHash), []byte(ch.MagicTokenHash)) != 1 {
		delete(m.magicIndex, tokHash)
		if ch != nil {
			delete(m.challenges, email)
		}
		return SessionStatus{}, "", ErrInvalidChallenge
	}

	delete(m.challenges, email)
	delete(m.magicIndex, tokHash)
	return m.issueSessionLocked(email, now)
}

func (m *Manager) issueSessionLocked(email string, now time.Time) (SessionStatus, string, error) {
	if len(m.allowedEmails) == 0 {
		m.registeredEmails[email] = true
	}
	sid, err := randomTokenHex(16)
	if err != nil {
		return SessionStatus{}, "", err
	}
	exp := now.Add(m.sessionTTL)
	rec := sessionRecord{
		ID:        sid,
		Email:     email,
		Role:      "admin",
		IssuedAt:  now,
		ExpiresAt: exp,
	}
	m.sessions[sid] = rec
	signed, err := m.signTokenLocked(rec)
	if err != nil {
		return SessionStatus{}, "", err
	}
	_ = m.saveLocked()

	return SessionStatus{
		Authenticated:    true,
		AuthRequired:     m.enabled,
		User:             &User{Email: email, Role: rec.Role},
		ExpiresAt:        exp.UTC().Format(time.RFC3339),
		ResendConfigured: m.mailer != nil && m.mailer.Configured(),
		DemoMode:         m.demoMode,
	}, signed, nil
}

// CheckRequest inspects header API key (`X-API-Key` or `Authorization: Bearer`) or session cookie,
// distinguishing expired sessions vs API keys and sliding valid cookie sessions forward past 25% of SessionTTL.
func (m *Manager) CheckRequest(r *http.Request) SessionStatus {
	st := SessionStatus{
		AuthRequired:     m != nil && m.enabled,
		ResendConfigured: m != nil && m.mailer != nil && m.mailer.Configured(),
		DemoMode:         m != nil && m.demoMode,
	}
	if m == nil {
		st.Authenticated = true
		st.AuthMethod = "none"
		st.Scope = ScopeFull
		return st
	}

	now := m.nowFn()
	hdrTok, fromAPIKeyHdr := extractHeaderCredential(r)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncFromDiskLocked()

	if hdrTok != "" {
		if stKey, handled := m.checkAPIKeyLocked(hdrTok, fromAPIKeyHdr, now); handled {
			stKey.AuthRequired = m.enabled
			stKey.ResendConfigured = st.ResendConfigured
			stKey.DemoMode = st.DemoMode
			if stKey.Authenticated {
				return stKey
			}
			if !m.enabled {
				st.Authenticated = true
				st.AuthMethod = "none"
				st.Scope = ScopeFull
			}
			return st
		}
	}

	raw := hdrTok
	if raw == "" {
		raw = extractCookieToken(r)
	}
	if raw == "" {
		if !m.enabled {
			st.Authenticated = true
			st.AuthMethod = "none"
			st.Scope = ScopeFull
		}
		return st
	}

	claims, sigOK := m.verifyTokenSignatureLocked(raw)
	if !sigOK {
		if !m.enabled {
			st.Authenticated = true
			st.AuthMethod = "none"
			st.Scope = ScopeFull
		}
		return st
	}

	rec, exists := m.sessions[claims.SID]
	expiredByClaim := now.Unix() > claims.Exp
	expiredByStore := !exists || rec.Revoked || now.After(rec.ExpiresAt)
	if expiredByClaim || expiredByStore {
		if !m.enabled {
			st.Authenticated = true
			st.AuthMethod = "none"
			st.Scope = ScopeFull
			return st
		}
		st.Authenticated = false
		st.SessionExpired = true
		st.ExpiredEmail = claims.Email
		return st
	}

	st.Authenticated = true
	st.AuthMethod = "session"
	st.Scope = ScopeFull
	st.User = &User{Email: rec.Email, Role: rec.Role}
	st.ExpiresAt = rec.ExpiresAt.UTC().Format(time.RFC3339)

	// Sliding renewal: refresh silently when session age >= 25% of SessionTTL.
	if now.Sub(time.Unix(claims.Iat, 0)) >= m.sessionTTL/4 {
		rec.IssuedAt = now
		rec.ExpiresAt = now.Add(m.sessionTTL)
		m.sessions[rec.ID] = rec
		if renewed, err := m.signTokenLocked(rec); err == nil {
			st.RefreshedToken = renewed
			st.ExpiresAt = rec.ExpiresAt.UTC().Format(time.RFC3339)
			_ = m.saveLocked()
		}
	}
	return st
}

// Logout revokes the caller's active session ID if present.
func (m *Manager) Logout(r *http.Request) {
	raw := extractRequestToken(r)
	if raw == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncFromDiskLocked()
	claims, sigOK := m.verifyTokenSignatureLocked(raw)
	if !sigOK {
		return
	}
	if rec, ok := m.sessions[claims.SID]; ok {
		rec.Revoked = true
		m.sessions[claims.SID] = rec
		_ = m.saveLocked()
	}
}

// SessionCookie builds an HttpOnly session cookie preserving user credentials safely across reloads.
func (m *Manager) SessionCookie(token string, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		MaxAge:   int(m.sessionTTL.Seconds()),
	}
}

// ClearSessionCookie clears gpufleet_session in the browser.
func ClearSessionCookie() *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	}
}

func (m *Manager) isEmailPermittedLocked(email string) bool {
	if len(m.allowedEmails) > 0 {
		return m.allowedEmails[email]
	}
	if len(m.registeredEmails) == 0 {
		return true // Bootstrap first operator user automatically.
	}
	return m.registeredEmails[email]
}

func (m *Manager) signTokenLocked(rec sessionRecord) (string, error) {
	claims := tokenClaims{
		SID:   rec.ID,
		Email: rec.Email,
		Role:  rec.Role,
		Iat:   rec.IssuedAt.Unix(),
		Exp:   rec.ExpiresAt.Unix(),
	}
	payloadRaw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadRaw)
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte(payloadB64))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadB64 + "." + sigB64, nil
}

func (m *Manager) verifyTokenSignatureLocked(tok string) (tokenClaims, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 {
		return tokenClaims{}, false
	}
	sigGot, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return tokenClaims{}, false
	}
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte(parts[0]))
	sigWant := mac.Sum(nil)
	if !hmac.Equal(sigGot, sigWant) {
		return tokenClaims{}, false
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return tokenClaims{}, false
	}
	var claims tokenClaims
	if err := json.Unmarshal(payloadRaw, &claims); err != nil {
		return tokenClaims{}, false
	}
	return claims, true
}

func (m *Manager) syncFromDiskLocked() {
	if m.statePath == "" || m.demoMode {
		return
	}
	info, err := os.Stat(m.statePath)
	if err != nil {
		return
	}
	if info.ModTime().Equal(m.stateModTime) && info.Size() == m.stateSize {
		return
	}
	_ = m.loadLocked()
}

func (m *Manager) loadLocked() error {
	info, statErr := os.Stat(m.statePath)
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		return err
	}
	var st persistedAuthState
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	if sec, err := hex.DecodeString(st.SecretHex); err == nil && len(sec) >= 16 {
		m.secret = sec
	}
	reg := make(map[string]bool, len(st.RegisteredEmails))
	for _, e := range st.RegisteredEmails {
		if norm := normalizeEmail(e); norm != "" {
			reg[norm] = true
		}
	}
	m.registeredEmails = reg

	now := m.nowFn()
	loadedSessions := make(map[string]sessionRecord, len(st.Sessions))
	for id, rec := range st.Sessions {
		if !rec.Revoked && now.Before(rec.ExpiresAt) {
			loadedSessions[id] = rec
		}
	}
	m.sessions = loadedSessions

	loadedKeys := make(map[string]apiKeyRecord, len(st.APIKeys))
	for id, rec := range st.APIKeys {
		if !rec.Revoked && (rec.ExpiresAt.IsZero() || now.Before(rec.ExpiresAt)) {
			if rec.Scope == "" {
				rec.Scope = ScopeFull
			}
			loadedKeys[id] = rec
		}
	}
	m.apiKeys = loadedKeys
	if statErr == nil {
		m.stateModTime = info.ModTime()
		m.stateSize = info.Size()
	}
	return nil
}

func (m *Manager) saveLocked() error {
	if m.statePath == "" || m.demoMode {
		return nil
	}
	now := m.nowFn()
	activeSessions := make(map[string]sessionRecord)
	for id, rec := range m.sessions {
		if !rec.Revoked && now.Before(rec.ExpiresAt) {
			activeSessions[id] = rec
		}
	}
	activeKeys := make(map[string]apiKeyRecord)
	for id, rec := range m.apiKeys {
		if !rec.Revoked && (rec.ExpiresAt.IsZero() || now.Before(rec.ExpiresAt)) {
			activeKeys[id] = rec
		}
	}
	reg := make([]string, 0, len(m.registeredEmails))
	for e := range m.registeredEmails {
		reg = append(reg, e)
	}
	st := persistedAuthState{
		SecretHex:        hex.EncodeToString(m.secret),
		RegisteredEmails: reg,
		Sessions:         activeSessions,
		APIKeys:          activeKeys,
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0o700); err != nil {
		return err
	}
	tmp := m.statePath + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.statePath); err != nil {
		return err
	}
	if info, err := os.Stat(m.statePath); err == nil {
		m.stateModTime = info.ModTime()
		m.stateSize = info.Size()
	}
	return nil
}

func extractHeaderCredential(r *http.Request) (tok string, fromAPIKeyHdr bool) {
	if r == nil {
		return "", false
	}
	if x := strings.TrimSpace(r.Header.Get("X-API-Key")); x != "" {
		return x, true
	}
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		return strings.TrimSpace(authz[7:]), false
	}
	return "", false
}

func extractCookieToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if c, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func extractRequestToken(r *http.Request) string {
	if tok := extractCookieToken(r); tok != "" {
		return tok
	}
	tok, _ := extractHeaderCredential(r)
	return tok
}

func normalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func isValidEmail(email string) bool {
	if email == "" || len(email) > 254 {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && strings.EqualFold(addr.Address, email) && strings.Contains(email, "@")
}

func hashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomDigits(n int) (string, error) {
	var b strings.Builder
	ten := big.NewInt(10)
	for range n {
		d, err := rand.Int(rand.Reader, ten)
		if err != nil {
			return "", err
		}
		b.WriteByte(byte('0' + d.Int64()))
	}
	return b.String(), nil
}

func randomTokenHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
