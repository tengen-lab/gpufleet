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
}
