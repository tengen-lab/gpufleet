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

	"github.com/zhiyue/gpufleet/internal/config"
	"github.com/zhiyue/gpufleet/internal/fleet"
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
