package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretStringRedaction(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AutoDL.Token = SecretString("secret-autodl-token-123")
	cfg.Tailscale.OAuthSecret = SecretString("tskey-client-secret-xyz")

	if got := cfg.AutoDL.Token.String(); got != "[REDACTED]" {
		t.Fatalf("unexpected String(): %q", got)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(raw), "secret-autodl-token-123") || strings.Contains(string(raw), "tskey-client-secret-xyz") {
		t.Fatalf("secret leaked in JSON output: %s", string(raw))
	}
}

func TestLoadConfigAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "gpufleet.json")
	if err := os.WriteFile(fp, []byte(`{"listen_addr":"127.0.0.1:9999","autodl":{"min_balance_yuan":50}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUTODL_TOKEN", "env-tok-abc")
	t.Setenv("COLAB_BIN", "/usr/local/bin/colab")
	t.Setenv("COLAB_MCP_PROJECT", "zhiyue-gpufleet-colab-test")
	t.Setenv("COLAB_PROVISION_MODE", "mcp_then_cli")

	cfg, err := Load(fp)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:9999" {
		t.Fatalf("unexpected ListenAddr: %q", cfg.ListenAddr)
	}
	if cfg.AutoDL.MinBalanceYuan != 50 {
		t.Fatalf("unexpected MinBalanceYuan: %v", cfg.AutoDL.MinBalanceYuan)
	}
	if cfg.AutoDL.Token.Value() != "env-tok-abc" {
		t.Fatalf("env override missing: %q", cfg.AutoDL.Token.Value())
	}
	if cfg.Colab.Bin != "/usr/local/bin/colab" {
		t.Fatalf("unexpected Colab.Bin: %q", cfg.Colab.Bin)
	}
	if cfg.Colab.MCPQuotaProject != "zhiyue-gpufleet-colab-test" {
		t.Fatalf("unexpected Colab.MCPQuotaProject: %q", cfg.Colab.MCPQuotaProject)
	}
	if cfg.Colab.ProvisionMode != "mcp_then_cli" {
		t.Fatalf("unexpected Colab.ProvisionMode: %q", cfg.Colab.ProvisionMode)
	}
}

func TestAPIKeyEnvAndRedaction(t *testing.T) {
	t.Setenv("GPUFLEET_API_KEY", "test-primary-secret-token")
	t.Setenv("GPUFLEET_API_KEYS", "observer:read:ro-secret-token,bot:full:rw-secret-token,bare-secret")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Auth.Enabled {
		t.Fatalf("expected cfg.Auth.Enabled=true when GPUFLEET_API_KEY is set")
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"test-primary-secret-token", "ro-secret-token", "rw-secret-token", "bare-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("API key leaked in JSON serialization: %s", string(raw))
		}
	}

	keys, err := ResolveStaticAPIKeys(cfg.Auth, nil)
	if err != nil {
		t.Fatalf("ResolveStaticAPIKeys: %v", err)
	}
	if len(keys) != 4 {
		t.Fatalf("expected 4 resolved static keys, got %d: %+v", len(keys), keys)
	}
	if keys[0].Name != "default-env" || keys[0].Scope != "full" {
		t.Fatalf("unexpected keys[0]: %+v", keys[0])
	}
	if keys[1].Name != "observer" || keys[1].Scope != "read" || keys[1].Token != "ro-secret-token" {
		t.Fatalf("unexpected keys[1]: %+v", keys[1])
	}
	if keys[3].Scope != "full" || keys[3].Token != "bare-secret" {
		t.Fatalf("unexpected keys[3]: %+v", keys[3])
	}
}
