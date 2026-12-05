package tailscale

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOAuthMintKeyListAndDeleteDevice(t *testing.T) {
	var tokenCalls atomic.Int32
	var deletedID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/oauth/token":
			tokenCalls.Add(1)
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if r.FormValue("client_id") != "cid" || r.FormValue("client_secret") != "csec" {
				t.Fatalf("unexpected oauth creds")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-abc",
				"expires_in":   3600,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/tailnet/-/keys":
			if r.Header.Get("Authorization") != "Bearer tok-abc" {
				t.Fatalf("missing bearer token")
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			createCap := body["capabilities"].(map[string]any)["devices"].(map[string]any)["create"].(map[string]any)
			if createCap["ephemeral"] != true || createCap["preauthorized"] != true || createCap["reusable"] != false {
				t.Fatalf("unexpected auth key capability flags: %+v", createCap)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":  "k123",
				"key": "tskey-auth-k123-SECRET",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/tailnet/-/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{
						"id":                 "dev-9",
						"hostname":           "gpufleet-autodl-1",
						"addresses":          []string{"100.80.1.9", "fd7a:115c::1"},
						"isEphemeral":        true,
						"connectedToControl": true,
					},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/device/dev-9":
			deletedID = "dev-9"
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("unexpected route: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := NewClient("-", "cid", "csec", WithBaseURL(srv.URL))
	k, err := client.MintAuthKey(context.Background(), MintKeyRequest{
		Tags:          []string{"tag:homelab"},
		Ephemeral:     true,
		Preauthorized: true,
	})
	if err != nil {
		t.Fatalf("MintAuthKey: %v", err)
	}
	if k.Key != "tskey-auth-k123-SECRET" || k.ID != "k123" {
		t.Fatalf("unexpected minted key: %+v", k)
	}

	devs, err := client.ListDevices(context.Background())
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].PrimaryIPv4() != "100.80.1.9" {
		t.Fatalf("unexpected devices: %+v", devs)
	}
	if err := client.DeleteDevice(context.Background(), "dev-9"); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}
	if deletedID != "dev-9" {
		t.Fatalf("delete did not fire")
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected OAuth token caching across 3 calls, got %d token calls", tokenCalls.Load())
	}
}

func TestRenderBootstrapPreviewAndUserspaceFlags(t *testing.T) {
	preview := RenderBootstrapScript(BootstrapParams{
		Hostname:        "gpufleet-colab-g4",
		Provider:        "colab",
		AuthKey:         "tskey-auth-REAL-SECRET-SHOULD-NOT-LEAK",
		Tags:            []string{"tag:homelab"},
		SOCKS5Port:      1055,
		HTTPProxyPort:   1056,
		PreferUserspace: true,
	}, true)

	if strings.Contains(preview, "REAL-SECRET") {
		t.Fatalf("preview leaked real auth key")
	}
	for _, want := range []string{
		"--tun=userspace-networking",
		"--socks5-server=",
		"--outbound-http-proxy-listen=",
		"--advertise-tags='tag:homelab'",
		"TAILSCALE_READY",
	} {
		if !strings.Contains(preview, want) {
			t.Fatalf("missing %q in bootstrap script:\n%s", want, preview)
		}
	}

	py := RenderColabPythonBootstrap(BootstrapParams{
		Hostname:        "gpufleet-colab-g4",
		PreferUserspace: true,
	}, true)
	if !strings.Contains(py, "subprocess.run(['bash', path]") {
		t.Fatalf("unexpected python wrapper:\n%s", py)
	}
}
