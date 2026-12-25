package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// SecretString holds sensitive values in memory while redacting them from logs and JSON dumps.
type SecretString string

// String redacts the underlying secret value.
func (s SecretString) String() string {
	if s == "" {
		return ""
	}
	return "[REDACTED]"
}

// MarshalJSON redacts the secret during JSON serialization.
func (s SecretString) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.String())
}

// Value returns the raw secret string for internal HTTP/CLI calls.
func (s SecretString) Value() string {
	return string(s)
}

// Config defines control-plane runtime settings across providers and web auth.
type Config struct {
	ListenAddr string          `json:"listen_addr"`
	StateFile  string          `json:"state_file"`
	WebDir     string          `json:"web_dir"`
	Auth       AuthConfig      `json:"auth"`
	Colab      ColabConfig     `json:"colab"`
	AutoDL     AutoDLConfig    `json:"autodl"`
	Tailscale  TailscaleConfig `json:"tailscale"`
	Slots      []SlotConfig    `json:"slots"`
}

// AuthConfig configures passwordless Resend email OTP + Magic Link login, sliding sessions, and agent API keys.
type AuthConfig struct {
	Enabled         bool                 `json:"enabled"`
	Secret          SecretString         `json:"secret,omitempty"`
	SecretRef       string               `json:"secret_ref,omitempty"`
	PublicURL       string               `json:"public_url"`
	ResendAPIKey    SecretString         `json:"resend_api_key,omitempty"`
	ResendAPIKeyRef string               `json:"resend_api_key_ref,omitempty"`
	ResendFromEmail string               `json:"resend_from_email"`
	AllowedEmails   []string             `json:"allowed_emails"`
	SessionTTLHours int                  `json:"session_ttl_hours"`
	APIKey          SecretString         `json:"api_key,omitempty"`
	APIKeyRef       string               `json:"api_key_ref,omitempty"`
	APIKeys         []StaticAPIKeyConfig `json:"api_keys,omitempty"`
}

// StaticAPIKeyConfig declares an environment/config-injected API key for agents and automation.
type StaticAPIKeyConfig struct {
	Name   string       `json:"name"`
	Key    SecretString `json:"key,omitempty"`
	KeyRef string       `json:"key_ref,omitempty"`
	Scope  string       `json:"scope,omitempty"` // "full" (default) or "read"
}

// ResolvedAPIKey holds a resolved static API key ready for registration with the auth manager.
type ResolvedAPIKey struct {
	Name  string
	Token string
	Scope string
}

// ColabConfig configures official `colab` CLI execution, optional Colab MCP provisioning, and anti-risk-control pacing.
type ColabConfig struct {
	Bin                   string  `json:"bin"`
	Auth                  string  `json:"auth"`
	SessionsConfig        string  `json:"sessions_config"`
	ProvisionMode         string  `json:"provision_mode,omitempty"`    // auto | cli | mcp | mcp_then_cli
	MCPQuotaProject       string  `json:"mcp_quota_project,omitempty"` // GCP project ID with colaboratory.googleapis.com enabled
	MCPEndpoint           string  `json:"mcp_endpoint,omitempty"`      // default https://colaboratory.googleapis.com/mcp
	MinBalanceCU          float64 `json:"min_balance_cu"`
	MaxActiveSessions     int     `json:"max_active_sessions"`
	PacingGridSec         int     `json:"pacing_grid_sec"`
	MinProbeGapSec        int     `json:"min_probe_gap_sec"`
	Post503ReconcileSec   int     `json:"post_503_reconcile_sec"`
	KeepaliveLSInterval   int     `json:"keepalive_ls_interval_sec"`
	KeepaliveExecInterval int     `json:"keepalive_exec_interval_sec"`
	LostConfirmations     int     `json:"lost_confirmations"`
}

// AutoDLConfig configures AutoDL OpenAPI credentials and stock scanning.
type AutoDLConfig struct {
	BaseURL         string       `json:"base_url"`
	Token           SecretString `json:"token,omitempty"`
	TokenRef        string       `json:"token_ref"`
	MinBalanceYuan  float64      `json:"min_balance_yuan"`
	DefaultRegions  []string     `json:"default_regions"`
	DefaultImage    string       `json:"default_image"`
	PollIntervalSec int          `json:"poll_interval_sec"`
}

// TailscaleConfig configures Tailscale OAuth v2 API and container userspace bootstrap defaults.
type TailscaleConfig struct {
	BaseURL           string       `json:"base_url"`
	Tailnet           string       `json:"tailnet"`
	OAuthClientID     SecretString `json:"oauth_client_id,omitempty"`
	OAuthClientIDRef  string       `json:"oauth_client_id_ref"`
	OAuthSecret       SecretString `json:"oauth_secret,omitempty"`
	OAuthSecretRef    string       `json:"oauth_secret_ref"`
	DefaultTags       []string     `json:"default_tags"`
	AuthKeyExpirySec  int          `json:"auth_key_expiry_sec"`
	SOCKS5Port        int          `json:"socks5_port"`
	HTTPProxyPort     int          `json:"http_proxy_port"`
	PreferUserspace   bool         `json:"prefer_userspace"`
	HostnamePrefix    string       `json:"hostname_prefix"`
}

// SlotConfig declares a desired GPU slot and ordered waterfall candidates.
type SlotConfig struct {
	ID                string            `json:"id"`
	Role              string            `json:"role"`
	Priority          int               `json:"priority,omitempty"`
	ReserveColabQuota bool              `json:"reserve_colab_quota,omitempty"`
	TargetCount       int               `json:"target_count"`
	JoinTailscale     bool              `json:"join_tailscale"`
	KeepaliveEnabled  bool              `json:"keepalive_enabled"`
	Candidates        []CandidateConfig `json:"candidates"`
}

// CandidateConfig defines one fallback step inside a desired compute slot.
type CandidateConfig struct {
	Provider     string  `json:"provider"`
	GPU          string  `json:"gpu"`
	Region       string  `json:"region,omitempty"`
	HighMem      bool    `json:"high_mem,omitempty"`
	MaxPriceYuan float64 `json:"max_price_yuan,omitempty"`
	ImageUUID    string  `json:"image_uuid,omitempty"`
}

// DefaultConfig returns sensible defaults aligned with personal multi-cloud operations.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	stateFile := "gpufleet.state.json"
	if home != "" {
		stateFile = filepath.Join(home, ".config", "gpufleet", "state.json")
	}
	return Config{
		ListenAddr: "127.0.0.1:8090",
		StateFile:  stateFile,
		WebDir:     "web/dist",
		Auth: AuthConfig{
			Enabled:         false,
			PublicURL:       "http://127.0.0.1:8090",
			ResendFromEmail: "GPUFleet <noreply@notifications.atoma.one>",
			SessionTTLHours: 720,
		},
		Colab: ColabConfig{
			Bin:                   "colab",
			Auth:                  "oauth2",
			ProvisionMode:         "auto",
			MCPEndpoint:           "https://colaboratory.googleapis.com/mcp",
			MinBalanceCU:          80.0,
			MaxActiveSessions:     3,
			PacingGridSec:         900,
			MinProbeGapSec:        12,
			Post503ReconcileSec:   18,
			KeepaliveLSInterval:   180,
			KeepaliveExecInterval: 900,
			LostConfirmations:     2,
		},
		AutoDL: AutoDLConfig{
			BaseURL:         "https://api.autodl.com",
			MinBalanceYuan:  20.0,
			DefaultRegions:  []string{"westDC2", "westDC3", "beijingDC2", "neimengDC1"},
			DefaultImage:    "base-image-l2t43iu6uk",
			PollIntervalSec: 3,
		},
		Tailscale: TailscaleConfig{
			BaseURL:          "https://api.tailscale.com",
			Tailnet:          "-",
			DefaultTags:      []string{"tag:homelab"},
			AuthKeyExpirySec: 600,
			SOCKS5Port:       1055,
			HTTPProxyPort:    1056,
			PreferUserspace:  true,
			HostnamePrefix:   "gpufleet",
		},
	}
}

// Load reads an optional JSON config file, applies environment overrides, and normalizes defaults.
func Load(path string) (Config, error) {
	cfg := DefaultConfig()
	if strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return Config{}, fmt.Errorf("read config %q: %w", path, err)
			}
		} else {
			if err := json.Unmarshal(data, &cfg); err != nil {
				return Config{}, fmt.Errorf("parse config %q: %w", path, err)
			}
		}
	}
	cfg.ApplyEnv()
	return cfg, nil
}

// ApplyEnv overlays standard environment variables onto the configuration.
func (c *Config) ApplyEnv() {
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_ADDR")); v != "" {
		c.ListenAddr = v
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_STATE_FILE")); v != "" {
		c.StateFile = v
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_BIN")); v != "" {
		c.Colab.Bin = v
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_SESSIONS_CONFIG")); v != "" {
		c.Colab.SessionsConfig = v
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_AUTH")); v != "" {
		c.Colab.Auth = v
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_PROVISION_MODE")); v != "" {
		c.Colab.ProvisionMode = v
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_MCP_PROJECT")); v != "" {
		c.Colab.MCPQuotaProject = v
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_MCP_ENDPOINT")); v != "" {
		c.Colab.MCPEndpoint = v
	}
	if v := strings.TrimSpace(os.Getenv("AUTODL_BASE_URL")); v != "" {
		c.AutoDL.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("AUTODL_TOKEN")); v != "" {
		c.AutoDL.Token = SecretString(v)
	}
	if v := strings.TrimSpace(os.Getenv("AUTODL_TOKEN_REF")); v != "" {
		c.AutoDL.TokenRef = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILSCALE_BASE_URL")); v != "" {
		c.Tailscale.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILSCALE_TAILNET")); v != "" {
		c.Tailscale.Tailnet = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILSCALE_OAUTH_CLIENT_ID")); v != "" {
		c.Tailscale.OAuthClientID = SecretString(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILSCALE_OAUTH_CLIENT_ID_REF")); v != "" {
		c.Tailscale.OAuthClientIDRef = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILSCALE_OAUTH_CLIENT_SECRET")); v != "" {
		c.Tailscale.OAuthSecret = SecretString(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILSCALE_OAUTH_CLIENT_SECRET_REF")); v != "" {
		c.Tailscale.OAuthSecretRef = v
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_AUTH_SECRET")); v != "" {
		c.Auth.Secret = SecretString(v)
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_AUTH_SECRET_REF")); v != "" {
		c.Auth.SecretRef = v
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_PUBLIC_URL")); v != "" {
		c.Auth.PublicURL = v
	}
	if v := strings.TrimSpace(os.Getenv("RESEND_API_KEY")); v != "" {
		c.Auth.ResendAPIKey = SecretString(v)
	}
	if v := strings.TrimSpace(os.Getenv("RESEND_API_KEY_REF")); v != "" {
		c.Auth.ResendAPIKeyRef = v
	}
	if v := strings.TrimSpace(os.Getenv("RESEND_FROM_EMAIL")); v != "" {
		c.Auth.ResendFromEmail = v
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_ALLOWED_EMAILS")); v != "" {
		var emails []string
		for _, part := range strings.Split(v, ",") {
			if e := strings.ToLower(strings.TrimSpace(part)); e != "" {
				emails = append(emails, e)
			}
		}
		if len(emails) > 0 {
			c.Auth.AllowedEmails = emails
		}
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_API_KEY")); v != "" {
		c.Auth.APIKey = SecretString(v)
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_API_KEY_REF")); v != "" {
		c.Auth.APIKeyRef = v
	}
	if v := strings.TrimSpace(os.Getenv("GPUFLEET_API_KEYS")); v != "" {
		for idx, rawEntry := range strings.Split(v, ",") {
			if entry := parseEnvAPIKeyEntry(rawEntry, idx+1); entry.Key != "" {
				c.Auth.APIKeys = append(c.Auth.APIKeys, entry)
			}
		}
	}
	explicitAuth := strings.ToLower(strings.TrimSpace(os.Getenv("GPUFLEET_AUTH_ENABLED")))
	switch explicitAuth {
	case "true", "1", "yes":
		c.Auth.Enabled = true
	case "false", "0", "no":
		c.Auth.Enabled = false
	default:
		if c.Auth.ResendAPIKey != "" || c.Auth.ResendAPIKeyRef != "" || len(c.Auth.AllowedEmails) > 0 ||
			c.Auth.APIKey != "" || c.Auth.APIKeyRef != "" || len(c.Auth.APIKeys) > 0 {
			c.Auth.Enabled = true
		}
	}
}

func parseEnvAPIKeyEntry(raw string, index int) StaticAPIKeyConfig {
	s := strings.TrimSpace(raw)
	if s == "" {
		return StaticAPIKeyConfig{}
	}
	parts3 := strings.SplitN(s, ":", 3)
	if len(parts3) == 3 {
		scope := strings.ToLower(strings.TrimSpace(parts3[1]))
		if scope == "full" || scope == "read" {
			tok := strings.TrimSpace(parts3[2])
			if tok == "" {
				return StaticAPIKeyConfig{}
			}
			name := strings.TrimSpace(parts3[0])
			if name == "" {
				name = fmt.Sprintf("env-%d", index)
			}
			return StaticAPIKeyConfig{Name: name, Key: SecretString(tok), Scope: scope}
		}
	}
	if parts2 := strings.SplitN(s, ":", 2); len(parts2) == 2 && strings.TrimSpace(parts2[1]) != "" {
		name := strings.TrimSpace(parts2[0])
		if name == "" {
			name = fmt.Sprintf("env-%d", index)
		}
		return StaticAPIKeyConfig{Name: name, Key: SecretString(strings.TrimSpace(parts2[1])), Scope: "full"}
	}
	return StaticAPIKeyConfig{Name: fmt.Sprintf("env-%d", index), Key: SecretString(s), Scope: "full"}
}

// ResolveStaticAPIKeys resolves literal/op:// static API keys from AuthConfig into memory.
func ResolveStaticAPIKeys(cfg AuthConfig, custom SecretResolver) ([]ResolvedAPIKey, error) {
	var out []ResolvedAPIKey
	if tok, err := ResolveSecret(cfg.APIKey, cfg.APIKeyRef, custom); err != nil {
		return nil, fmt.Errorf("resolve auth.api_key: %w", err)
	} else if tok != "" {
		out = append(out, ResolvedAPIKey{Name: "default-env", Token: tok, Scope: "full"})
	}
	for i, item := range cfg.APIKeys {
		tok, err := ResolveSecret(item.Key, item.KeyRef, custom)
		if err != nil {
			return nil, fmt.Errorf("resolve auth.api_keys[%d]: %w", i, err)
		}
		if tok == "" {
			continue
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = fmt.Sprintf("env-%d", i+1)
		}
		scope := strings.ToLower(strings.TrimSpace(item.Scope))
		if scope == "" {
			scope = "full"
		}
		if scope != "full" && scope != "read" {
			return nil, fmt.Errorf("auth.api_keys[%d] invalid scope %q (want full or read)", i, item.Scope)
		}
		out = append(out, ResolvedAPIKey{Name: name, Token: tok, Scope: scope})
	}
	return out, nil
}

// SecretResolver fetches secret values from literal config/env or 1Password `op://` references.
type SecretResolver func(ref string) (string, error)

// ResolveSecret returns direct if non-empty, or resolves ref (handling op:// references via 1Password CLI).
func ResolveSecret(direct SecretString, ref string, custom SecretResolver) (string, error) {
	if s := strings.TrimSpace(direct.Value()); s != "" {
		return s, nil
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if custom != nil {
		return custom(ref)
	}
	if strings.HasPrefix(ref, "op://") {
		return readOnePasswordSecret(ref)
	}
	return "", fmt.Errorf("unsupported secret reference %q", ref)
}

func readOnePasswordSecret(ref string) (string, error) {
	bin := "op-personal"
	if _, err := exec.LookPath(bin); err != nil {
		bin = "op"
	}
	out, err := exec.Command(bin, "read", "-n", ref).Output()
	if err != nil {
		return "", fmt.Errorf("%s read %s: %w", bin, ref, err)
	}
	return strings.TrimSpace(string(out)), nil
}
