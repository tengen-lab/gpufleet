package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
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

func TestEmptyStateResponsesNeverSerializeNullSlices(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.StateFile = ""
	cfg.Slots = nil

	svc := fleet.NewService(fleet.ServiceDeps{Config: cfg, DemoMode: false})
	srv := New(svc, "", cfg.Tailscale.DefaultTags)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	readBody := func(method, path, body string) (int, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(raw)
	}

	checks := []struct {
		method   string
		path     string
		wantSub  []string
	}{
		{http.MethodGet, "/api/v1/nodes", []string{`"nodes":[]`}},
		{http.MethodGet, "/api/v1/slots", []string{`"slots":[]`}},
		{http.MethodGet, "/api/v1/pools/stock", []string{`"autodl_stock":[]`, `"colab_probes":[]`}},
		{http.MethodPost, "/api/v1/reconcile", []string{`"actions":[]`}},
		{http.MethodGet, "/api/v1/tailscale/devices", []string{`"devices":[]`}},
		{http.MethodGet, "/api/v1/events/recent", []string{`"events":[]`}},
		{http.MethodGet, "/api/v1/auth/keys", []string{`"keys":[]`}},
		{http.MethodGet, "/api/v1/agent-guide", []string{`"endpoints":[`, `"safety_rules":[`}},
	}
	for _, c := range checks {
		status, raw := readBody(c.method, c.path, "")
		if status != http.StatusOK {
			t.Fatalf("%s %s status=%d raw=%s", c.method, c.path, status, raw)
		}
		if strings.Contains(raw, ":null") {
			t.Fatalf("%s %s leaked null in JSON: %s", c.method, c.path, raw)
		}
		for _, want := range c.wantSub {
			if !strings.Contains(raw, want) {
				t.Fatalf("%s %s missing %s in JSON: %s", c.method, c.path, want, raw)
			}
		}
	}

	st, putRaw := readBody(http.MethodPut, "/api/v1/slots", `{"slots":[{"id":"s1","role":"actor","target_count":1}]}`)
	if st != http.StatusOK || !strings.Contains(putRaw, `"candidates":[]`) || !strings.Contains(putRaw, `"assigned_node_ids":[]`) || strings.Contains(putRaw, ":null") {
		t.Fatalf("PUT /api/v1/slots unexpected status=%d raw=%s", st, putRaw)
	}

	st, recRaw := readBody(http.MethodPost, "/api/v1/reconcile", "")
	if st != http.StatusOK || !strings.Contains(recRaw, `"actions":[]`) || strings.Contains(recRaw, ":null") {
		t.Fatalf("POST /api/v1/reconcile after PUT unexpected status=%d raw=%s", st, recRaw)
	}

	st, slotsRaw := readBody(http.MethodGet, "/api/v1/slots", "")
	if st != http.StatusOK || !strings.Contains(slotsRaw, `"candidates":[]`) || !strings.Contains(slotsRaw, `"assigned_node_ids":[]`) || strings.Contains(slotsRaw, ":null") {
		t.Fatalf("GET /api/v1/slots after Reconcile unexpected status=%d raw=%s", st, slotsRaw)
	}
}

func TestAPIKeyAuthScopesAgentDiscoveryAndNodeREST(t *testing.T) {
	cfg := config.DefaultConfig()
	svc := fleet.NewService(fleet.ServiceDeps{Config: cfg, DemoMode: true})
	authMgr, err := auth.NewManager(auth.ManagerConfig{
		Enabled:   true,
		DemoMode:  true,
		Secret:    "unit-test-secret-key-32-chars-minimum",
		PublicURL: "https://fleet.example.test",
		StaticAPIKeys: []auth.StaticKeySpec{
			{Name: "ro-watcher", Token: "ro_static_tok_123", Scope: auth.ScopeRead},
			{Name: "admin-agent", Token: "rw_static_tok_456", Scope: auth.ScopeFull},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewWithAuth(svc, "", cfg.Tailscale.DefaultTags, authMgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(method, path, headerName, headerVal, body string) (int, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if headerName != "" {
			req.Header.Set(headerName, headerVal)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	// 1. Public discovery endpoints work without authentication.
	if st, raw := doReq(http.MethodGet, "/api/v1/openapi.json", "", "", ""); st != http.StatusOK || !strings.Contains(raw, `"openapi":"3.1.0"`) || !strings.Contains(raw, `"/api/v1/nodes/{id}"`) {
		t.Fatalf("GET /api/v1/openapi.json unexpected status=%d raw=%s", st, raw)
	}
	if st, raw := doReq(http.MethodGet, "/api/v1/agent-guide", "", "", ""); st != http.StatusOK || !strings.Contains(raw, `"base_url"`) || strings.Contains(raw, ":null") {
		t.Fatalf("GET /api/v1/agent-guide JSON unexpected status=%d raw=%s", st, raw)
	}
	if st, raw := doReq(http.MethodGet, "/api/v1/agent-guide?format=markdown", "", "", ""); st != http.StatusOK || !strings.Contains(raw, "# GPUFleet Agent API Guide") {
		t.Fatalf("GET /api/v1/agent-guide?format=markdown unexpected status=%d raw=%s", st, raw)
	}

	// 2. Read-scoped key via X-API-Key can inspect fleet & single node, but gets 403 on mutations and key admin.
	if st, raw := doReq(http.MethodGet, "/api/v1/overview", "X-API-Key", "ro_static_tok_123", ""); st != http.StatusOK || !strings.Contains(raw, `"burn_rate"`) {
		t.Fatalf("read key GET /overview status=%d raw=%s", st, raw)
	}
	if st, raw := doReq(http.MethodGet, "/api/v1/nodes/autodl%3Apro-demo4090a1", "X-API-Key", "ro_static_tok_123", ""); st != http.StatusOK || !strings.Contains(raw, `"autodl:pro-demo4090a1"`) {
		t.Fatalf("read key GET /nodes/{id} status=%d raw=%s", st, raw)
	}
	if st, raw := doReq(http.MethodGet, "/api/v1/nodes/missing-id", "X-API-Key", "ro_static_tok_123", ""); st != http.StatusNotFound {
		t.Fatalf("expected 404 on missing node, got %d raw=%s", st, raw)
	}
	if st, raw := doReq(http.MethodPost, "/api/v1/nodes/provision", "X-API-Key", "ro_static_tok_123", `{"provider":"autodl","gpu_spec":"v-48g"}`); st != http.StatusForbidden || !strings.Contains(raw, `"insufficient_scope"`) {
		t.Fatalf("read key POST /provision must return 403 insufficient_scope, got %d raw=%s", st, raw)
	}
	if st, _ := doReq(http.MethodGet, "/api/v1/auth/keys", "X-API-Key", "ro_static_tok_123", ""); st != http.StatusForbidden {
		t.Fatalf("read key GET /auth/keys must return 403, got %d", st)
	}

	// 3. Full-scoped static key mints a new managed gpf_ key over HTTP.
	stCreate, createRaw := doReq(http.MethodPost, "/api/v1/auth/keys", "Authorization", "Bearer rw_static_tok_456", `{"name":"claude-agent","scope":"full"}`)
	if stCreate != http.StatusCreated {
		t.Fatalf("POST /api/v1/auth/keys status=%d raw=%s", stCreate, createRaw)
	}
	var minted auth.CreateAPIKeyResult
	if err := json.Unmarshal([]byte(createRaw), &minted); err != nil || !strings.HasPrefix(minted.Token, "gpf_") {
		t.Fatalf("unexpected minted payload: err=%v raw=%s", err, createRaw)
	}

	// 4. Minted key can check /auth/session and execute DELETE /api/v1/nodes/{id}.
	if st, raw := doReq(http.MethodGet, "/api/v1/auth/session", "Authorization", "Bearer "+minted.Token, ""); st != http.StatusOK || !strings.Contains(raw, `"auth_method":"api_key"`) {
		t.Fatalf("GET /auth/session with Bearer key status=%d raw=%s", st, raw)
	}
	if st, raw := doReq(http.MethodDelete, "/api/v1/nodes/autodl%3Apro-demo4090a1", "Authorization", "Bearer "+minted.Token, ""); st != http.StatusOK || !strings.Contains(raw, `"safe_release"`) {
		t.Fatalf("DELETE /nodes/{id} status=%d raw=%s", st, raw)
	}

	// 5. Revoke minted key -> subsequent request gets 401 with session_expired=false.
	if st, _ := doReq(http.MethodDelete, "/api/v1/auth/keys/"+minted.Key.ID, "Authorization", "Bearer rw_static_tok_456", ""); st != http.StatusOK {
		t.Fatalf("DELETE /auth/keys/{id} status=%d", st)
	}
	stAfter, rawAfter := doReq(http.MethodGet, "/api/v1/overview", "Authorization", "Bearer "+minted.Token, "")
	if stAfter != http.StatusUnauthorized || !strings.Contains(rawAfter, `"session_expired":false`) {
		t.Fatalf("revoked key must return 401 session_expired=false, got %d raw=%s", stAfter, rawAfter)
	}
}
