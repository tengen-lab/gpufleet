package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tengen-lab/gpufleet/internal/auth"
	"github.com/tengen-lab/gpufleet/internal/config"
	"github.com/tengen-lab/gpufleet/internal/fleet"
	"github.com/tengen-lab/gpufleet/internal/server"
)

func TestCLITokenAndAPIRemoteClient(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")
	authStatePath := filepath.Join(dir, "auth.state.json")

	// 1. Create, list, and inspect a persistent API key via `gpufleet token`.
	if err := cmdToken(context.Background(), []string{"create", "--state-file", stateFile, "--name", "cli-test", "--scope", "full"}); err != nil {
		t.Fatalf("cmdToken create: %v", err)
	}
	if err := cmdToken(context.Background(), []string{"list", "--state-file", stateFile}); err != nil {
		t.Fatalf("cmdToken list: %v", err)
	}

	// Mint a verifiable key into authStatePath for testing `gpufleet api` against a live server.
	mgr, err := auth.NewManager(auth.ManagerConfig{
		Enabled:   true,
		StatePath: authStatePath,
		Secret:    "cli-test-secret-key-minimum-32-chars",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := mgr.CreateAPIKey(auth.CreateAPIKeyRequest{Name: "remote-agent", Scope: auth.ScopeFull}, "test")
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	svc := fleet.NewService(fleet.ServiceDeps{Config: cfg, DemoMode: true})
	srv := server.NewWithAuth(svc, "", cfg.Tailscale.DefaultTags, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 2. Drive public & protected routes through `cmdAPI`.
	for _, args := range [][]string{
		{"guide", "--url", ts.URL, "--markdown"},
		{"overview", "--url", ts.URL, "--api-key", res.Token},
		{"nodes", "--url", ts.URL, "--api-key", res.Token},
		{"node", "--url", ts.URL, "--api-key", res.Token, "--id", "autodl:pro-demo4090a1"},
		{"provision", "--url", ts.URL, "--api-key", res.Token, "--provider", "autodl", "--gpu", "v-48g", "--name", "cli-gpu"},
		{"release", "--url", ts.URL, "--api-key", res.Token, "--id", "autodl:pro-demo4090a1"},
	} {
		if err := cmdAPI(context.Background(), args); err != nil {
			t.Fatalf("cmdAPI %v failed: %v", args, err)
		}
	}

	// 3. Revoke key and verify subsequent `cmdAPI` fails cleanly with HTTP 401.
	if err := cmdToken(context.Background(), []string{"revoke", "--state-file", stateFile, "--id", res.Key.ID}); err != nil {
		t.Fatalf("cmdToken revoke: %v", err)
	}
	err = cmdAPI(context.Background(), []string{"overview", "--url", ts.URL, "--api-key", res.Token})
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected HTTP 401 after revoke, got %v", err)
	}
}
