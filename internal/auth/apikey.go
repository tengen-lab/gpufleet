package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// ScopeFull permits both read queries and mutating fleet/auth operations.
	ScopeFull = "full"
	// ScopeRead permits only read-only GET endpoints and SSE streams.
	ScopeRead = "read"
)

var (
	ErrAPIKeyNotFound     = errors.New("auth: api key not found")
	ErrStaticKeyImmutable = errors.New("auth: static environment api key cannot be revoked via API")
)

// StaticKeySpec registers an immutable environment/config-supplied API key in memory.
type StaticKeySpec struct {
	Name  string
	Token string
	Scope string
}

// APIKey is the redacted public metadata view of an agent API key.
type APIKey struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	Scope      string `json:"scope"`
	Source     string `json:"source"` // "managed" | "env"
	CreatedBy  string `json:"created_by"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
	LastUsedAt string `json:"last_used_at"`
}

// CreateAPIKeyRequest configures a newly minted managed agent API key.
type CreateAPIKeyRequest struct {
	Name    string `json:"name"`
	Scope   string `json:"scope,omitempty"`
	TTLDays int    `json:"ttl_days,omitempty"`
}

// CreateAPIKeyResult is returned once when minting an API key; Token is never retrievable again.
type CreateAPIKeyResult struct {
	OK    bool   `json:"ok"`
	Token string `json:"token"`
	Key   APIKey `json:"key"`
}

type apiKeyRecord struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Prefix     string    `json:"prefix"`
	TokenHash  string    `json:"token_hash"`
	Scope      string    `json:"scope"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at,omitempty"`
	LastUsedAt time.Time `json:"last_used_at,omitempty"`
	Revoked    bool      `json:"revoked,omitempty"`
}

type staticKeyRecord struct {
	ID         string
	Name       string
	Prefix     string
	TokenHash  string
	Scope      string
	LastUsedAt time.Time
}

func normalizeScope(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ScopeFull, nil
	}
	if s != ScopeFull && s != ScopeRead {
		return "", fmt.Errorf("invalid api key scope %q (want %q or %q)", raw, ScopeFull, ScopeRead)
	}
	return s, nil
}

func roleForScope(scope string) string {
	if scope == ScopeRead {
		return "viewer"
	}
	return "admin"
}

func tokenPrefix(tok string) string {
	switch {
	case len(tok) > 16:
		return tok[:12] + "..."
	case len(tok) > 8:
		return tok[:4] + "..."
	default:
		return "****"
	}
}

func (m *Manager) registerStaticKeysLocked(specs []StaticKeySpec) error {
	for idx, spec := range specs {
		tok := strings.TrimSpace(spec.Token)
		if tok == "" {
			continue
		}
		scope, err := normalizeScope(spec.Scope)
		if err != nil {
			return err
		}
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			name = fmt.Sprintf("env-%d", idx+1)
		}
		sumHex := hashString(tok)
		m.staticKeys = append(m.staticKeys, staticKeyRecord{
			ID:        "env_" + sumHex[:12],
			Name:      name,
			Prefix:    tokenPrefix(tok),
			TokenHash: sumHex,
			Scope:     scope,
		})
	}
	return nil
}

// CreateAPIKey mints a persistent `gpf_` API token for autonomous agents and CLIs.
func (m *Manager) CreateAPIKey(req CreateAPIKeyRequest, createdBy string) (CreateAPIKeyResult, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return CreateAPIKeyResult{}, fmt.Errorf("api key name is required")
	}
	if len(name) > 80 {
		return CreateAPIKeyResult{}, fmt.Errorf("api key name exceeds 80 characters")
	}
	scope, err := normalizeScope(req.Scope)
	if err != nil {
		return CreateAPIKeyResult{}, err
	}
	if req.TTLDays < 0 {
		return CreateAPIKeyResult{}, fmt.Errorf("ttl_days must be >= 0")
	}

	rawSuffix, err := randomTokenHex(16)
	if err != nil {
		return CreateAPIKeyResult{}, err
	}
	idSuffix, err := randomTokenHex(6)
	if err != nil {
		return CreateAPIKeyResult{}, err
	}

	rawToken := "gpf_" + rawSuffix
	now := m.nowFn().UTC()
	var exp time.Time
	if req.TTLDays > 0 {
		exp = now.Add(time.Duration(req.TTLDays) * 24 * time.Hour)
	}
	creator := strings.TrimSpace(createdBy)
	if creator == "" {
		creator = "local"
	}

	rec := apiKeyRecord{
		ID:        "key_" + idSuffix,
		Name:      name,
		Prefix:    tokenPrefix(rawToken),
		TokenHash: hashString(rawToken),
		Scope:     scope,
		CreatedBy: creator,
		CreatedAt: now,
		ExpiresAt: exp,
	}

	m.mu.Lock()
	m.syncFromDiskLocked()
	m.apiKeys[rec.ID] = rec
	saveErr := m.saveLocked()
	m.mu.Unlock()
	if saveErr != nil {
		return CreateAPIKeyResult{}, fmt.Errorf("persist api key: %w", saveErr)
	}

	return CreateAPIKeyResult{
		OK:    true,
		Token: rawToken,
		Key:   rec.publicView(),
	}, nil
}

// ListAPIKeys returns redacted metadata for both env-injected and managed API keys (never nil).
func (m *Manager) ListAPIKeys() []APIKey {
	if m == nil {
		return []APIKey{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncFromDiskLocked()

	now := m.nowFn().UTC()
	out := make([]APIKey, 0, len(m.staticKeys)+len(m.apiKeys))
	for _, sk := range m.staticKeys {
		out = append(out, APIKey{
			ID:         sk.ID,
			Name:       sk.Name,
			Prefix:     sk.Prefix,
			Scope:      sk.Scope,
			Source:     "env",
			CreatedBy:  "env",
			LastUsedAt: formatOptionalTime(sk.LastUsedAt),
		})
	}
	managed := make([]APIKey, 0, len(m.apiKeys))
	for _, rec := range m.apiKeys {
		if rec.Revoked {
			continue
		}
		if !rec.ExpiresAt.IsZero() && now.After(rec.ExpiresAt) {
			continue
		}
		managed = append(managed, rec.publicView())
	}
	sort.Slice(managed, func(i, j int) bool {
		if managed[i].CreatedAt != managed[j].CreatedAt {
			return managed[i].CreatedAt > managed[j].CreatedAt
		}
		return managed[i].ID < managed[j].ID
	})
	return append(out, managed...)
}

// RevokeAPIKey permanently disables a managed API key by ID.
func (m *Manager) RevokeAPIKey(id string) error {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return ErrAPIKeyNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncFromDiskLocked()

	for _, sk := range m.staticKeys {
		if sk.ID == cleanID {
			return ErrStaticKeyImmutable
		}
	}
	rec, ok := m.apiKeys[cleanID]
	if !ok || rec.Revoked {
		return ErrAPIKeyNotFound
	}
	rec.Revoked = true
	m.apiKeys[cleanID] = rec
	return m.saveLocked()
}

func (m *Manager) checkAPIKeyLocked(raw string, fromAPIKeyHeader bool, now time.Time) (SessionStatus, bool) {
	gotHash := hashString(raw)

	for i := range m.staticKeys {
		sk := &m.staticKeys[i]
		if subtle.ConstantTimeCompare([]byte(gotHash), []byte(sk.TokenHash)) == 1 {
			sk.LastUsedAt = now.UTC()
			return SessionStatus{
				Authenticated: true,
				AuthMethod:    "api_key",
				Scope:         sk.Scope,
				KeyID:         sk.ID,
				User:          &User{Email: "agent:" + sk.Name, Role: roleForScope(sk.Scope)},
			}, true
		}
	}

	for id, rec := range m.apiKeys {
		if subtle.ConstantTimeCompare([]byte(gotHash), []byte(rec.TokenHash)) == 1 {
			if rec.Revoked || (!rec.ExpiresAt.IsZero() && now.After(rec.ExpiresAt)) {
				return SessionStatus{Authenticated: false}, true
			}
			needSave := now.Sub(rec.LastUsedAt) >= time.Minute
			rec.LastUsedAt = now.UTC()
			m.apiKeys[id] = rec
			if needSave {
				_ = m.saveLocked()
			}
			return SessionStatus{
				Authenticated: true,
				AuthMethod:    "api_key",
				Scope:         rec.Scope,
				KeyID:         rec.ID,
				User:          &User{Email: "agent:" + rec.Name, Role: roleForScope(rec.Scope)},
				ExpiresAt:     formatOptionalTime(rec.ExpiresAt),
			}, true
		}
	}

	if fromAPIKeyHeader || strings.HasPrefix(raw, "gpf_") {
		return SessionStatus{Authenticated: false}, true
	}
	return SessionStatus{}, false
}

func (r apiKeyRecord) publicView() APIKey {
	return APIKey{
		ID:         r.ID,
		Name:       r.Name,
		Prefix:     r.Prefix,
		Scope:      r.Scope,
		Source:     "managed",
		CreatedBy:  r.CreatedBy,
		CreatedAt:  formatOptionalTime(r.CreatedAt),
		ExpiresAt:  formatOptionalTime(r.ExpiresAt),
		LastUsedAt: formatOptionalTime(r.LastUsedAt),
	}
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
