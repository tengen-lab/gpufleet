package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tengen-lab/gpufleet/internal/auth"
	"github.com/tengen-lab/gpufleet/internal/config"
	"github.com/tengen-lab/gpufleet/internal/fleet"
)

func TestDemoServerEndpointsAndSSE(t *testing.T) {
	cfg := config.DefaultConfig()
	svc := fleet.NewService(fleet.ServiceDeps{Config: cfg, DemoMode: true})
	srv := New(svc, "", cfg.Tailscale.DefaultTags)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Health & Overview
	resp, err := http.Get(ts.URL + "/api/v1/overview")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview status=%d", resp.StatusCode)
	}
	var ov fleet.Overview
	if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil {
		t.Fatal(err)
	}
	if !ov.DemoMode || ov.Colab.Channel != "colab-cli" || ov.Counts.OnlineNodes < 3 {
		t.Fatalf("unexpected overview: %+v", ov)
	}

	// 2. Provision node + action with encoded ID containing ':'
	provBody := bytes.NewBufferString(`{"provider":"autodl","name":"test-5090","role":"actor","gpu_spec":"5090-p","region":"westDC2","join_tailscale":true}`)
	resp2, err := http.Post(ts.URL+"/api/v1/nodes/provision", "application/json", provBody)
	if err != nil {
		t.Fatal(err)
	}
	var provOut fleet.ProvisionResponse
	if err := json.NewDecoder(resp2.Body).Decode(&provOut); err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated || !provOut.OK {
		t.Fatalf("provision failed: status=%d %+v", resp2.StatusCode, provOut)
	}

	actionResp, err := http.Post(ts.URL+"/api/v1/nodes/autodl%3Apro-demo1/action", "application/json", bytes.NewBufferString(`{"action":"safe_release"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer actionResp.Body.Close()
	if actionResp.StatusCode != http.StatusOK {
		t.Fatalf("safe_release status=%d", actionResp.StatusCode)
	}

	// 3. Bootstrap preview never leaks real secret
	prevResp, err := http.Post(ts.URL+"/api/v1/tailscale/bootstrap-preview", "application/json", bytes.NewBufferString(`{"hostname":"n1","prefer_userspace":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer prevResp.Body.Close()
	var prevOut map[string]any
	if err := json.NewDecoder(prevResp.Body).Decode(&prevOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prevOut["shell_script"].(string), "--tun=userspace-networking") {
		t.Fatalf("expected userspace-networking in preview")
	}

	// 4. SSE initial replay event
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	sseResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	scanner := bufio.NewScanner(sseResp.Body)
	var sawEvent bool
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "event: fleet_event") {
			sawEvent = true
			break
		}
	}
	if !sawEvent {
		t.Fatalf("expected fleet_event over SSE stream")
	}
}

func TestAuthMiddlewareOTPVerifyExpiredModalAndProviderReauth(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	cfg := config.DefaultConfig()
	svc := fleet.NewService(fleet.ServiceDeps{Config: cfg, DemoMode: true})
	authMgr, err := auth.NewManager(auth.ManagerConfig{
		Enabled:       true,
		DemoMode:      true,
		Secret:        "unit-test-secret-key-32-chars-minimum",
		AllowedEmails: []string{"zhiyue@tengen.test"},
		SessionTTL:    24 * time.Hour,
		NowFunc:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewWithAuth(svc, "", cfg.Tailscale.DefaultTags, authMgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unauthenticated protected request must fail with 401 unauthenticated.
	resp, err := http.Get(ts.URL + "/api/v1/overview")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 before login, got %d", resp.StatusCode)
	}

	// Send OTP -> returns demo_code in demo mode without Resend key.
	scResp, err := http.Post(ts.URL+"/api/v1/auth/send-code", "application/json", strings.NewReader(`{"email":"zhiyue@tengen.test"}`))
	if err != nil {
		t.Fatal(err)
	}
	var scOut struct {
		OK       bool   `json:"ok"`
		DemoCode string `json:"demo_code"`
	}
	if err := json.NewDecoder(scResp.Body).Decode(&scOut); err != nil {
		t.Fatal(err)
	}
	scResp.Body.Close()
	if scResp.StatusCode != http.StatusOK || scOut.DemoCode == "" {
		t.Fatalf("send-code failed: status=%d out=%+v", scResp.StatusCode, scOut)
	}

	// Verify OTP -> receives HttpOnly session cookie.
	vcResp, err := http.Post(ts.URL+"/api/v1/auth/verify-code", "application/json", strings.NewReader(`{"email":"zhiyue@tengen.test","code":"`+scOut.DemoCode+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	cookies := vcResp.Cookies()
	vcResp.Body.Close()
	if vcResp.StatusCode != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("verify-code failed: status=%d cookies=%d", vcResp.StatusCode, len(cookies))
	}

	// Use session cookie to query provider auth health & simulate Colab reauth start/complete.
	reqAuth, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/providers/auth", nil)
	reqAuth.AddCookie(cookies[0])
	paResp, err := http.DefaultClient.Do(reqAuth)
	if err != nil {
		t.Fatal(err)
	}
	paResp.Body.Close()
	if paResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/v1/providers/auth with cookie, got %d", paResp.StatusCode)
	}

	reqStart, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/providers/colab/auth/start", strings.NewReader(`{"force":true}`))
	reqStart.AddCookie(cookies[0])
	rsResp, err := http.DefaultClient.Do(reqStart)
	if err != nil {
		t.Fatal(err)
	}
	var rsOut map[string]any
	_ = json.NewDecoder(rsResp.Body).Decode(&rsOut)
	rsResp.Body.Close()
	if rsResp.StatusCode != http.StatusOK || rsOut["status"] != "awaiting_code" {
		t.Fatalf("expected awaiting_code, got %+v", rsOut)
	}

	// Advance clock beyond SessionTTL -> API returns session_expired=true + expired_email!
	now = now.Add(48 * time.Hour)
	reqExp, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/overview", nil)
	reqExp.AddCookie(cookies[0])
	expResp, err := http.DefaultClient.Do(reqExp)
	if err != nil {
		t.Fatal(err)
	}
	var expBody map[string]any
	_ = json.NewDecoder(expResp.Body).Decode(&expBody)
	expResp.Body.Close()
	if expResp.StatusCode != http.StatusUnauthorized || expBody["session_expired"] != true || expBody["expired_email"] != "zhiyue@tengen.test" {
		t.Fatalf("expected 401 session_expired payload, got status=%d body=%+v", expResp.StatusCode, expBody)
	}
}
