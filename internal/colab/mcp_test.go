package colab

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubTokenProvider struct {
	tokens      []string
	idx         int
	invalidated int
	err         error
}

func (s *stubTokenProvider) AccessToken(context.Context) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	if len(s.tokens) == 0 {
		return "tok-default", nil
	}
	i := s.idx
	if i >= len(s.tokens) {
		i = len(s.tokens) - 1
	}
	s.idx++
	return s.tokens[i], nil
}

func (s *stubTokenProvider) Invalidate() {
	s.invalidated++
}

func TestMCPResolveSpecAndCaching(t *testing.T) {
	var specCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			t.Fatalf("unexpected Authorization header: %q", got)
		}
		if got := r.Header.Get("x-goog-user-project"); got != "my-proj-123" {
			t.Fatalf("unexpected x-goog-user-project header: %q", got)
		}
		var req mcpRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode rpc request: %v", err)
		}
		if req.Params["name"] != "list_runtime_specs" {
			t.Fatalf("unexpected tool name: %v", req.Params["name"])
		}
		specCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"structuredContent": map[string]any{
					"runtimeSpecs": []map[string]any{
						{"eligible": true, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "A100", "shape": "SHAPE_HIGHMEM"}},
						{"eligible": true, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "A100", "shape": "SHAPE_STANDARD"}},
						{"eligible": true, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "G4", "shape": "SHAPE_STANDARD"}},
						{"eligible": false, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "B200", "shape": "SHAPE_STANDARD"}},
						{"eligible": true, "key": map[string]any{"variant": "VARIANT_TPU", "accelerator": "V5E1", "shape": "SHAPE_STANDARD"}},
					},
				},
			},
		})
	}))
	defer srv.Close()

	mcp := NewMCPClient("my-proj-123", &stubTokenProvider{tokens: []string{"tok-1"}}, WithMCPEndpoint(srv.URL))

	// A100 + HighMem picks SHAPE_HIGHMEM.
	spec, err := mcp.ResolveSpec(context.Background(), "A100", true)
	if err != nil {
		t.Fatalf("ResolveSpec(A100, highMem): %v", err)
	}
	if spec.Variant != "VARIANT_GPU" || spec.Accelerator != "A100" || spec.Shape != "SHAPE_HIGHMEM" {
		t.Fatalf("unexpected A100 spec: %+v", spec)
	}

	// G4 + HighMem falls back gracefully to SHAPE_STANDARD and hits cache (no second RPC).
	spec, err = mcp.ResolveSpec(context.Background(), "g4", true)
	if err != nil {
		t.Fatalf("ResolveSpec(G4, highMem): %v", err)
	}
	if spec.Accelerator != "G4" || spec.Shape != "SHAPE_STANDARD" {
		t.Fatalf("unexpected G4 spec: %+v", spec)
	}
	if specCalls.Load() != 1 {
		t.Fatalf("expected cached list_runtime_specs (1 call), got %d", specCalls.Load())
	}

	// TPU V5E1 maps to VARIANT_TPU.
	spec, err = mcp.ResolveSpec(context.Background(), "v5e1", false)
	if err != nil || spec.Variant != "VARIANT_TPU" || spec.Accelerator != "V5E1" {
		t.Fatalf("unexpected TPU spec: %+v err=%v", spec, err)
	}

	// Ineligible accelerator returns ErrEntitlement.
	if _, err := mcp.ResolveSpec(context.Background(), "B200", false); !errors.Is(err, ErrEntitlement) {
		t.Fatalf("expected ErrEntitlement for B200, got %v", err)
	}
}

func TestMCPCreateRuntimeIdempotentDeadlineRetryAndSSE(t *testing.T) {
	var seenReqIDs []string
	var attempt int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mcpRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		args, _ := req.Params["arguments"].(map[string]any)
		seenReqIDs = append(seenReqIDs, args["requestId"].(string))
		attempt++
		if attempt == 1 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "DEADLINE_EXCEEDED: runtime creation still pending"}},
				},
			})
			return
		}
		// Return SSE frame on second attempt to verify SSE decoding too.
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"structuredContent": map[string]any{
					"name": "runtimes/gpu-g4-s-abc123",
					"runtimeSpec": map[string]any{
						"variant":     "VARIANT_GPU",
						"accelerator": "G4",
						"shape":       "SHAPE_STANDARD",
					},
					"connectionInfo": map[string]any{
						"token":      "proxy-tok-1",
						"url":        "https://proxy.example.test",
						"expireTime": "2026-12-25T10:00:00Z",
					},
				},
			},
		})
		_, _ = w.Write([]byte("event: message\ndata: " + string(payload) + "\n\n"))
	}))
	defer srv.Close()

	mcp := NewMCPClient(
		"my-proj",
		&stubTokenProvider{tokens: []string{"tok-1"}},
		WithMCPEndpoint(srv.URL),
		WithMCPUUIDFunc(func() (string, error) { return "11111111-2222-4333-8444-555555555555", nil }),
		WithMCPSleepFunc(func(context.Context, time.Duration) error { return nil }),
	)

	rt, err := mcp.CreateRuntime(context.Background(), RuntimeSpecKey{Variant: "VARIANT_GPU", Accelerator: "G4", Shape: "SHAPE_STANDARD"})
	if err != nil {
		t.Fatalf("CreateRuntime: %v", err)
	}
	if rt.RuntimeID() != "gpu-g4-s-abc123" || rt.ConnectionInfo.Token != "proxy-tok-1" {
		t.Fatalf("unexpected MCPRuntime: %+v", rt)
	}
	if len(seenReqIDs) != 2 || seenReqIDs[0] != seenReqIDs[1] || seenReqIDs[0] != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("DEADLINE_EXCEEDED retry must reuse identical requestId, got %v", seenReqIDs)
	}
}

func TestMCPErrorClassificationAnd401TokenRefresh(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		msg     string
		wantErr error
	}{
		{"pool_no_capacity", 200, "FAILED_PRECONDITION: no capacity for accelerator G4", ErrPoolUnavailable},
		{"too_many_runtimes", 200, "FAILED_PRECONDITION: user has too many active runtimes", ErrCircuitBreaker},
		{"rate_limited", 429, "RESOURCE_EXHAUSTED: rate limit exceeded", ErrCircuitBreaker},
		{"missing_iam", 403, "Caller does not have required permission roles/serviceusage.serviceUsageConsumer", ErrMCPConfig},
		{"missing_quota_proj", 403, "The colaboratory.googleapis.com API requires a quota project", ErrMCPConfig},
		{"auth_expired", 401, "UNAUTHENTICATED: Request had invalid authentication credentials", ErrAuthExpired},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyMCPError("create_runtime", tc.status, tc.msg)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("classifyMCPError(%d, %q) = %v; want %v", tc.status, tc.msg, err, tc.wantErr)
			}
		})
	}

	// Verify 401 invalidates token and retries once with a fresh token.
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req mcpRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if calls == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": "UNAUTHENTICATED"}}},
			})
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok-fresh" {
			t.Fatalf("expected refreshed token on retry, got %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"structuredContent": map[string]any{"runtimes": []any{}}},
		})
	}))
	defer srv.Close()

	tp := &stubTokenProvider{tokens: []string{"tok-stale", "tok-fresh"}}
	mcp := NewMCPClient("proj-1", tp, WithMCPEndpoint(srv.URL))
	runtimes, err := mcp.ListRuntimes(context.Background())
	if err != nil {
		t.Fatalf("ListRuntimes after 401 refresh: %v", err)
	}
	if len(runtimes) != 0 || tp.invalidated != 1 || calls != 2 {
		t.Fatalf("expected 1 invalidation and 2 calls, got invalidated=%d calls=%d", tp.invalidated, calls)
	}
}

func TestCLIClientMCPProvisionThenAdoptAndFallbackPolicy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mcpRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Params["name"] {
		case "list_runtime_specs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"structuredContent": map[string]any{
						"runtimeSpecs": []map[string]any{
							{"eligible": true, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "G4", "shape": "SHAPE_STANDARD"}},
							{"eligible": true, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "H100", "shape": "SHAPE_STANDARD"}},
						},
					},
				},
			})
		case "create_runtime":
			args, _ := req.Params["arguments"].(map[string]any)
			rtObj, _ := args["runtime"].(map[string]any)
			specObj, _ := rtObj["runtimeSpec"].(map[string]any)
			if specObj["accelerator"] == "H100" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "FAILED_PRECONDITION: no capacity for H100"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"structuredContent": map[string]any{
						"name": "runtimes/gpu-g4-s-mcp999",
						"runtimeSpec": map[string]any{
							"variant":     "VARIANT_GPU",
							"accelerator": "G4",
							"shape":       "SHAPE_STANDARD",
						},
						"connectionInfo": map[string]any{
							"token":      "proxy-tok",
							"url":        "https://proxy.example.test",
							"expireTime": "2026-12-25T10:00:00Z",
						},
					},
				},
			})
		}
	}))
	defer srv.Close()

	var preferEndpointArg string
	var cliNewCalls int
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if len(c.args) > 0 && c.args[0] == "new" {
				cliNewCalls++
				return "[colab] Session READY.", "", nil
			}
			if len(c.args) > 0 && c.args[len(c.args)-1] == "sessions" {
				return "[?] gpu-g4-s-mcp999 | Hardware: G4 | Shape: Standard | Variant: GPU\n", "", nil
			}
			if len(c.args) > 1 && c.args[0] == "-c" {
				if len(c.args) >= 7 {
					preferEndpointArg = c.args[6]
				}
				return `ADOPTED:{"name":"slot-learner-colab","endpoint":"gpu-g4-s-mcp999","hardware":"G4","machine_shape":"STANDARD","variant":"GPU"}` + "\n", "", nil
			}
			return "", "", nil
		},
	}

	mcp := NewMCPClient("proj-1", &stubTokenProvider{tokens: []string{"tok-1"}}, WithMCPEndpoint(srv.URL))
	cli := NewCLIClient(
		"colab", "oauth2", "/tmp/sessions.json",
		WithRunner(runner),
		WithMinProbeGap(0),
		WithAdoptRetryDelay(0),
		WithProvisionMode(ProvisionModeMCPThenCLI),
		WithMCPClient(mcp),
	)

	if got := cli.ChannelName(); got != "colab-mcp+cli" {
		t.Fatalf("expected channel colab-mcp+cli, got %q", got)
	}

	// G4 allocates via MCP and gets adopted into colab CLI with prefer_endpoint.
	sess, err := cli.CreateSession(context.Background(), CreateSessionRequest{SessionName: "slot-learner-colab", GPU: "G4", HighMem: true})
	if err != nil {
		t.Fatalf("CreateSession(G4 via MCP): %v", err)
	}
	if sess.Name != "slot-learner-colab" || sess.Endpoint != "gpu-g4-s-mcp999" || sess.Hardware != "G4" || sess.Orphan {
		t.Fatalf("unexpected adopted session: %+v", sess)
	}
	if preferEndpointArg != "gpu-g4-s-mcp999" {
		t.Fatalf("expected prefer_endpoint=gpu-g4-s-mcp999 passed to adopt script, got %q", preferEndpointArg)
	}
	if cliNewCalls != 0 {
		t.Fatalf("colab new must not run when MCP succeeded")
	}

	// H100 returns FAILED_PRECONDITION (no capacity) -> ErrPoolUnavailable and must NOT double-probe via CLI.
	_, err = cli.CreateSession(context.Background(), CreateSessionRequest{SessionName: "slot-h100", GPU: "H100"})
	if !errors.Is(err, ErrPoolUnavailable) {
		t.Fatalf("expected ErrPoolUnavailable for H100, got %v", err)
	}
	if cliNewCalls != 0 {
		t.Fatalf("mcp_then_cli must NOT fall back to colab new after authoritative ErrPoolUnavailable, got %d calls", cliNewCalls)
	}
}

func TestCLIClientMCPRegisterStoreFallbackAndConfigFallback(t *testing.T) {
	// Case 1: MCP succeeds but server sessions list doesn't show orphan yet -> registers directly into colab store.
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mcpRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Params["name"] == "list_runtime_specs" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"structuredContent": map[string]any{
					"runtimeSpecs": []map[string]any{
						{"eligible": true, "key": map[string]any{"variant": "VARIANT_GPU", "accelerator": "A100", "shape": "SHAPE_HIGHMEM"}},
					},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"structuredContent": map[string]any{
				"name":           "runtimes/gpu-a100-direct-1",
				"runtimeSpec":    map[string]any{"variant": "VARIANT_GPU", "accelerator": "A100", "shape": "SHAPE_HIGHMEM"},
				"connectionInfo": map[string]any{"token": "ptok", "url": "https://rt.example", "expireTime": "2026-12-25T10:00:00Z"},
			}},
		})
	}))
	defer srvOK.Close()

	var registeredPayload string
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if len(c.args) > 0 && c.args[len(c.args)-1] == "sessions" {
				return "[colab] No active sessions found on server.\n", "", nil
			}
			if len(c.args) > 1 && c.args[0] == "-c" && strings.Contains(c.args[1], "REGISTERED:") {
				registeredPayload = c.args[4]
				return `REGISTERED:{"name":"a100-1","endpoint":"gpu-a100-direct-1","hardware":"A100","machine_shape":"HIGHMEM","variant":"GPU"}` + "\n", "", nil
			}
			return "", "", nil
		},
	}

	cli := NewCLIClient(
		"colab", "oauth2", "/tmp/sessions.json",
		WithRunner(runner),
		WithMinProbeGap(0),
		WithAdoptRetryDelay(0),
		WithMCPClient(NewMCPClient("proj-1", &stubTokenProvider{tokens: []string{"tok"}}, WithMCPEndpoint(srvOK.URL))),
	)
	sess, err := cli.CreateSession(context.Background(), CreateSessionRequest{SessionName: "a100-1", GPU: "A100", HighMem: true})
	if err != nil {
		t.Fatalf("CreateSession register fallback: %v", err)
	}
	if sess.Endpoint != "gpu-a100-direct-1" || sess.MachineShape != "HIGHMEM" || !strings.Contains(registeredPayload, `"token":"ptok"`) {
		t.Fatalf("unexpected registered session=%+v payload=%s", sess, registeredPayload)
	}

	// Case 2: mcp_then_cli falls back to CLI `colab new` when MCP hits ErrMCPConfig.
	srvCfgErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mcpRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": "The colaboratory.googleapis.com API requires a quota project"}}},
		})
	}))
	defer srvCfgErr.Close()

	var cliCalled bool
	runner2 := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if len(c.args) > 0 && c.args[0] == "new" {
				cliCalled = true
				return "[colab] Session READY.", "", nil
			}
			return "", "", nil
		},
	}
	cli2 := NewCLIClient(
		"colab", "", "",
		WithRunner(runner2),
		WithMinProbeGap(0),
		WithProvisionMode(ProvisionModeMCPThenCLI),
		WithMCPClient(NewMCPClient("bad-proj", &stubTokenProvider{tokens: []string{"tok"}}, WithMCPEndpoint(srvCfgErr.URL))),
	)
	if _, err := cli2.CreateSession(context.Background(), CreateSessionRequest{SessionName: "fallback-1", GPU: "T4"}); err != nil || !cliCalled {
		t.Fatalf("expected mcp_then_cli fallback to CLI on ErrMCPConfig, cliCalled=%v err=%v", cliCalled, err)
	}
}
