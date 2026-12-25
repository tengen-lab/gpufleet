package colab

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultMCPEndpoint is Google's official hosted remote Colab MCP server endpoint.
const DefaultMCPEndpoint = "https://colaboratory.googleapis.com/mcp"

// ProvisionMode controls how Colab runtimes are allocated.
const (
	ProvisionModeAuto       = "auto"         // Use MCP when quota project is configured, otherwise CLI.
	ProvisionModeCLI        = "cli"          // Strictly use official `colab new`.
	ProvisionModeMCP        = "mcp"          // Strictly use official Colab MCP `create_runtime` + CLI adopt.
	ProvisionModeMCPThenCLI = "mcp_then_cli" // Try MCP first; fall back to CLI only on transport/config failures.
)

// ErrMCPConfig indicates the GCP quota project or IAM permission for Colab MCP is misconfigured.
var ErrMCPConfig = errors.New("colab: mcp quota project or IAM permission misconfigured")

var errMCPDeadlineExceeded = errors.New("colab mcp: deadline exceeded (runtime creation still in progress)")

// RuntimeSpecKey identifies a Colab runtime hardware specification in the Colab MCP API.
type RuntimeSpecKey struct {
	Variant     string `json:"variant"`     // VARIANT_CPU | VARIANT_GPU | VARIANT_TPU
	Accelerator string `json:"accelerator"` // e.g. "G4", "A100", "H100", "L4", "T4", "V5E1", "NONE"
	Shape       string `json:"shape"`       // SHAPE_STANDARD | SHAPE_HIGHMEM
}

// RuntimeSpec describes one runtime configuration and user eligibility from `list_runtime_specs`.
type RuntimeSpec struct {
	Eligible bool           `json:"eligible"`
	Key      RuntimeSpecKey `json:"key"`
}

// RuntimeConnectionInfo holds the short-lived Jupyter proxy credentials returned by Colab MCP.
type RuntimeConnectionInfo struct {
	Token      string `json:"token"`
	ExpireTime string `json:"expireTime"`
	URL        string `json:"url"`
}

// MCPRuntime represents a Colab managed runtime returned by `create_runtime` / `list_runtimes`.
type MCPRuntime struct {
	Name           string                `json:"name"`
	RuntimeSpec    RuntimeSpecKey        `json:"runtimeSpec"`
	Version        string                `json:"version,omitempty"`
	ConnectionInfo RuntimeConnectionInfo `json:"connectionInfo,omitempty"`
}

// RuntimeID extracts `{runtime_id}` from `runtimes/{runtime_id}`.
func (r MCPRuntime) RuntimeID() string {
	name := strings.TrimSpace(r.Name)
	return strings.TrimPrefix(name, "runtimes/")
}

// AccessTokenProvider supplies OAuth2 Bearer access tokens for the official Colab MCP server.
type AccessTokenProvider interface {
	AccessToken(ctx context.Context) (string, error)
	Invalidate()
}

const exportColabTokenPyScript = `import json, sys
from colab_cli.auth import AuthProvider, get_credentials
from google.auth.transport.requests import Request
auth_mode = sys.argv[1] if len(sys.argv) > 1 else "oauth2"
provider = AuthProvider.ADC if auth_mode.lower() == "adc" else AuthProvider.OAUTH2
sess = get_credentials(provider=provider)
creds = sess.credentials
if not creds.valid or creds.expired:
    creds.refresh(Request())
exp = creds.expiry.isoformat() + "Z" if getattr(creds, "expiry", None) and creds.expiry.tzinfo is None else (creds.expiry.isoformat() if getattr(creds, "expiry", None) else "")
print("TOKEN_JSON:" + json.dumps({"token": creds.token, "expiry": exp}))`

// CLIAccessTokenProvider reuses colab-cli's existing OAuth2/ADC keyring credentials with in-memory caching.
type CLIAccessTokenProvider struct {
	cli   *CLIClient
	nowFn func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

// NewCLIAccessTokenProvider constructs a token provider backed by an existing CLIClient's credentials.
func NewCLIAccessTokenProvider(cli *CLIClient) *CLIAccessTokenProvider {
	nowFn := time.Now
	if cli != nil && cli.nowFn != nil {
		nowFn = cli.nowFn
	}
	return &CLIAccessTokenProvider{
		cli:   cli,
		nowFn: nowFn,
	}
}

// Invalidate drops the cached access token so the next call refreshes from colab-cli's keyring.
func (p *CLIAccessTokenProvider) Invalidate() {
	p.mu.Lock()
	p.token = ""
	p.expiresAt = time.Time{}
	p.mu.Unlock()
}

// AccessToken returns a valid Bearer token, refreshing via colab-cli's credential store when needed.
func (p *CLIAccessTokenProvider) AccessToken(ctx context.Context) (string, error) {
	if p.cli == nil {
		return "", fmt.Errorf("%w: colab CLI not configured", ErrAuthExpired)
	}
	now := p.nowFn()
	p.mu.Lock()
	if p.token != "" && (p.expiresAt.IsZero() || now.Add(2*time.Minute).Before(p.expiresAt)) {
		tok := p.token
		p.mu.Unlock()
		return tok, nil
	}
	p.mu.Unlock()

	pyBin := p.cli.ResolvePythonInterpreter()
	stdout, stderr, err := p.cli.runner.Run(
		ctx,
		pyBin,
		[]string{"-c", exportColabTokenPyScript, p.cli.AuthMode()},
		p.cli.defaultEnv(),
		"",
	)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if classified := classifyCLIError(combined); classified != nil {
		return "", classified
	}
	if err != nil {
		return "", fmt.Errorf("read colab oauth access token: %w (%s)", err, combined)
	}
	for _, line := range strings.Split(stdout, "\n") {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "TOKEN_JSON:") {
			continue
		}
		var payload struct {
			Token  string `json:"token"`
			Expiry string `json:"expiry"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(trim, "TOKEN_JSON:")), &payload); err != nil {
			return "", fmt.Errorf("parse colab oauth token payload: %w", err)
		}
		if strings.TrimSpace(payload.Token) == "" {
			return "", fmt.Errorf("%w: empty access token returned from colab keyring", ErrAuthExpired)
		}
		exp := now.Add(50 * time.Minute)
		if payload.Expiry != "" {
			if parsed, pErr := time.Parse(time.RFC3339, payload.Expiry); pErr == nil {
				exp = parsed
			} else if parsed, pErr := time.Parse(time.RFC3339Nano, payload.Expiry); pErr == nil {
				exp = parsed
			}
		}
		p.mu.Lock()
		p.token = payload.Token
		p.expiresAt = exp
		p.mu.Unlock()
		return payload.Token, nil
	}
	return "", fmt.Errorf("%w: no TOKEN_JSON emitted by colab credential helper", ErrAuthExpired)
}

// MCPClient talks to Google's official hosted remote Colab MCP server (`https://colaboratory.googleapis.com/mcp`).
type MCPClient struct {
	endpoint       string
	quotaProject   string
	tokenProvider  AccessTokenProvider
	httpClient     *http.Client
	nowFn          func() time.Time
	uuidFn         func() (string, error)
	sleepFn        func(context.Context, time.Duration) error
	specCacheTTL   time.Duration
	deadlineRetryN int
	reqSeq         atomic.Int64

	specMu        sync.RWMutex
	cachedSpecs   []RuntimeSpec
	cachedSpecsAt time.Time
}

// MCPOption customizes an MCPClient.
type MCPOption func(*MCPClient)

// WithMCPEndpoint overrides the hosted Colab MCP URL (primarily for tests or custom gateways).
func WithMCPEndpoint(endpoint string) MCPOption {
	return func(m *MCPClient) {
		if strings.TrimSpace(endpoint) != "" {
			m.endpoint = strings.TrimSpace(endpoint)
		}
	}
}

// WithMCPHTTPClient injects a custom *http.Client.
func WithMCPHTTPClient(hc *http.Client) MCPOption {
	return func(m *MCPClient) {
		if hc != nil {
			m.httpClient = hc
		}
	}
}

// WithMCPNowFunc overrides the clock for tests.
func WithMCPNowFunc(fn func() time.Time) MCPOption {
	return func(m *MCPClient) {
		if fn != nil {
			m.nowFn = fn
		}
	}
}

// WithMCPUUIDFunc overrides UUIDv4 generation for deterministic tests.
func WithMCPUUIDFunc(fn func() (string, error)) MCPOption {
	return func(m *MCPClient) {
		if fn != nil {
			m.uuidFn = fn
		}
	}
}

// WithMCPSleepFunc overrides backoff waiting between DEADLINE_EXCEEDED retries.
func WithMCPSleepFunc(fn func(context.Context, time.Duration) error) MCPOption {
	return func(m *MCPClient) {
		if fn != nil {
			m.sleepFn = fn
		}
	}
}

// WithMCPDeadlineRetries sets how many times create_runtime repeats with the same requestId on DEADLINE_EXCEEDED.
func WithMCPDeadlineRetries(n int) MCPOption {
	return func(m *MCPClient) {
		if n >= 0 {
			m.deadlineRetryN = n
		}
	}
}

// NewMCPClient constructs an official Colab MCP client bound to a GCP quota project.
func NewMCPClient(quotaProject string, tokenProvider AccessTokenProvider, opts ...MCPOption) *MCPClient {
	m := &MCPClient{
		endpoint:       DefaultMCPEndpoint,
		quotaProject:   strings.TrimSpace(quotaProject),
		tokenProvider:  tokenProvider,
		httpClient:     &http.Client{Timeout: 3 * time.Minute},
		nowFn:          time.Now,
		uuidFn:         newUUIDv4,
		sleepFn:        sleepCtx,
		specCacheTTL:   10 * time.Minute,
		deadlineRetryN: 2,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// Configured reports whether the MCP client has both a GCP quota project and a token provider.
func (m *MCPClient) Configured() bool {
	return m != nil && m.quotaProject != "" && m.tokenProvider != nil
}

// QuotaProject returns the configured GCP project ID sent in `x-goog-user-project`.
func (m *MCPClient) QuotaProject() string {
	if m == nil {
		return ""
	}
	return m.quotaProject
}

// InvalidateToken clears any cached OAuth access token (e.g. after Web OAuth re-authentication).
func (m *MCPClient) InvalidateToken() {
	if m != nil && m.tokenProvider != nil {
		m.tokenProvider.Invalidate()
	}
}

// ListRuntimeSpecs returns cached or fresh runtime specs from `list_runtime_specs`.
func (m *MCPClient) ListRuntimeSpecs(ctx context.Context) ([]RuntimeSpec, error) {
	now := m.nowFn()
	m.specMu.RLock()
	if len(m.cachedSpecs) > 0 && now.Sub(m.cachedSpecsAt) < m.specCacheTTL {
		out := append([]RuntimeSpec(nil), m.cachedSpecs...)
		m.specMu.RUnlock()
		return out, nil
	}
	m.specMu.RUnlock()
	return m.ListRuntimeSpecsFresh(ctx)
}

// ListRuntimeSpecsFresh bypasses the local spec cache and queries `list_runtime_specs`.
func (m *MCPClient) ListRuntimeSpecsFresh(ctx context.Context) ([]RuntimeSpec, error) {
	var resp struct {
		RuntimeSpecs []RuntimeSpec `json:"runtimeSpecs"`
	}
	if err := m.callTool(ctx, "list_runtime_specs", map[string]any{}, &resp); err != nil {
		return nil, err
	}
	m.specMu.Lock()
	m.cachedSpecs = append([]RuntimeSpec(nil), resp.RuntimeSpecs...)
	m.cachedSpecsAt = m.nowFn()
	m.specMu.Unlock()
	return resp.RuntimeSpecs, nil
}

// ResolveSpec selects the best eligible RuntimeSpecKey matching the requested accelerator and highMem preference.
func (m *MCPClient) ResolveSpec(ctx context.Context, gpu string, highMem bool) (RuntimeSpecKey, error) {
	specs, err := m.ListRuntimeSpecs(ctx)
	if err != nil {
		return RuntimeSpecKey{}, err
	}
	wantAccel := strings.ToUpper(strings.TrimSpace(gpu))
	wantVariant := "VARIANT_GPU"
	switch wantAccel {
	case "", "NONE", "CPU":
		wantAccel = "NONE"
		wantVariant = "VARIANT_CPU"
	case "V5E1", "V6E1", "V2-8", "V5E-1", "V6E-1":
		wantVariant = "VARIANT_TPU"
		wantAccel = strings.ReplaceAll(wantAccel, "-", "")
	}

	var matched []RuntimeSpec
	var ineligibleFound bool
	for _, sp := range specs {
		accel := strings.ToUpper(strings.TrimSpace(sp.Key.Accelerator))
		variant := strings.ToUpper(strings.TrimSpace(sp.Key.Variant))
		if accel != wantAccel {
			continue
		}
		if wantVariant != "" && variant != "" && variant != wantVariant {
			continue
		}
		if !sp.Eligible {
			ineligibleFound = true
			continue
		}
		matched = append(matched, sp)
	}
	if len(matched) == 0 {
		if ineligibleFound {
			return RuntimeSpecKey{}, fmt.Errorf("%w: account is not eligible for %s", ErrEntitlement, wantAccel)
		}
		return RuntimeSpecKey{}, fmt.Errorf("%w: accelerator %q not present in Colab runtime specs", ErrEntitlement, wantAccel)
	}

	preferredShape := "SHAPE_STANDARD"
	if highMem {
		preferredShape = "SHAPE_HIGHMEM"
	}
	for _, sp := range matched {
		if strings.ToUpper(sp.Key.Shape) == preferredShape {
			return sp.Key, nil
		}
	}
	// If High-RAM was requested for a single-shape accelerator (e.g. G4, H100, L4, TPU), fall back cleanly to Standard.
	for _, sp := range matched {
		if strings.ToUpper(sp.Key.Shape) == "SHAPE_STANDARD" {
			return sp.Key, nil
		}
	}
	return matched[0].Key, nil
}

// ListRuntimes lists active runtimes assigned to the user via `list_runtimes`.
func (m *MCPClient) ListRuntimes(ctx context.Context) ([]MCPRuntime, error) {
	var resp struct {
		Runtimes []MCPRuntime `json:"runtimes"`
	}
	if err := m.callTool(ctx, "list_runtimes", map[string]any{}, &resp); err != nil {
		return nil, err
	}
	if resp.Runtimes == nil {
		return []MCPRuntime{}, nil
	}
	return resp.Runtimes, nil
}

// CreateRuntime calls Colab MCP `create_runtime` with an idempotent UUIDv4 requestId.
// On DEADLINE_EXCEEDED, it repeats the identical requestId to continue waiting for the in-flight runtime instead of creating a duplicate.
func (m *MCPClient) CreateRuntime(ctx context.Context, spec RuntimeSpecKey) (MCPRuntime, error) {
	reqID, err := m.uuidFn()
	if err != nil {
		return MCPRuntime{}, fmt.Errorf("generate mcp requestId: %w", err)
	}
	args := map[string]any{
		"requestId": reqID,
		"runtime": map[string]any{
			"runtimeSpec": spec,
		},
	}

	var lastErr error
	for attempt := 0; attempt <= m.deadlineRetryN; attempt++ {
		var rt MCPRuntime
		err := m.callTool(ctx, "create_runtime", args, &rt)
		if err == nil {
			return rt, nil
		}
		lastErr = err
		if !errors.Is(err, errMCPDeadlineExceeded) || attempt == m.deadlineRetryN {
			break
		}
		if sleepErr := m.sleepFn(ctx, 2*time.Second); sleepErr != nil {
			return MCPRuntime{}, fmt.Errorf("%w: waiting after DEADLINE_EXCEEDED (%s): %v", ErrPoolUnavailable, reqID, sleepErr)
		}
	}
	if errors.Is(lastErr, errMCPDeadlineExceeded) {
		return MCPRuntime{}, fmt.Errorf("%w: create_runtime timed out after retries (requestId=%s): %v", ErrPoolUnavailable, reqID, lastErr)
	}
	return MCPRuntime{}, lastErr
}

type mcpRPCRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      int64          `json:"id"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
	Result *struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content,omitempty"`
	} `json:"result,omitempty"`
}

func (m *MCPClient) callTool(ctx context.Context, toolName string, args map[string]any, out any) error {
	if !m.Configured() {
		return fmt.Errorf("%w: mcp quota project not configured", ErrMCPConfig)
	}
	err := m.callToolOnce(ctx, toolName, args, out)
	if errors.Is(err, ErrAuthExpired) {
		// Invalidate cached token and retry once in case a cached access token just expired.
		m.tokenProvider.Invalidate()
		return m.callToolOnce(ctx, toolName, args, out)
	}
	return err
}

func (m *MCPClient) callToolOnce(ctx context.Context, toolName string, args map[string]any, out any) error {
	token, err := m.tokenProvider.AccessToken(ctx)
	if err != nil {
		return err
	}
	reqPayload := mcpRPCRequest{
		JSONRPC: "2.0",
		ID:      m.reqSeq.Add(1),
		Method:  "tools/call",
		Params: map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return fmt.Errorf("marshal mcp request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("build mcp http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("x-goog-user-project", m.quotaProject)

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %v", errMCPDeadlineExceeded, err)
		}
		return fmt.Errorf("mcp %s http error: %w", toolName, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read mcp %s response: %w", toolName, err)
	}

	rpcResp, parseErr := decodeMCPRPCResponse(resp.Header.Get("Content-Type"), raw)
	if parseErr != nil {
		if resp.StatusCode >= 400 {
			return classifyMCPError(toolName, resp.StatusCode, string(raw))
		}
		return fmt.Errorf("parse mcp %s response (http %d): %w", toolName, resp.StatusCode, parseErr)
	}

	if rpcResp.Error != nil {
		return classifyMCPError(toolName, resp.StatusCode, fmt.Sprintf("rpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message))
	}
	if rpcResp.Result == nil {
		if resp.StatusCode >= 400 {
			return classifyMCPError(toolName, resp.StatusCode, string(raw))
		}
		return fmt.Errorf("mcp %s returned empty result", toolName)
	}
	if rpcResp.Result.IsError || resp.StatusCode >= 400 {
		msg := extractMCPContentText(rpcResp)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return classifyMCPError(toolName, resp.StatusCode, msg)
	}

	if out == nil {
		return nil
	}
	if len(rpcResp.Result.StructuredContent) > 0 && string(rpcResp.Result.StructuredContent) != "null" {
		if err := json.Unmarshal(rpcResp.Result.StructuredContent, out); err == nil {
			return nil
		}
	}
	txt := extractMCPContentText(rpcResp)
	if txt == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(txt), out); err != nil {
		return fmt.Errorf("decode mcp %s result JSON: %w", toolName, err)
	}
	return nil
}

func decodeMCPRPCResponse(contentType string, raw []byte) (mcpRPCResponse, error) {
	var out mcpRPCResponse
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out, fmt.Errorf("empty body")
	}
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") || bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte("data:")) {
		sc := bufio.NewScanner(bytes.NewReader(trimmed))
		sc.Buffer(make([]byte, 0, 16384), 2<<20)
		var lastData []byte
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if payload != "" && payload != "[DONE]" {
					lastData = []byte(payload)
				}
			}
		}
		if len(lastData) == 0 {
			return out, fmt.Errorf("no data frame in SSE response")
		}
		if err := json.Unmarshal(lastData, &out); err != nil {
			return out, err
		}
		return out, nil
	}
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return out, err
	}
	return out, nil
}

func extractMCPContentText(resp mcpRPCResponse) string {
	if resp.Result == nil {
		return ""
	}
	parts := make([]string, 0, len(resp.Result.Content))
	for _, c := range resp.Result.Content {
		if t := strings.TrimSpace(c.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func classifyMCPError(toolName string, statusCode int, msg string) error {
	trimmed := strings.TrimSpace(msg)
	lower := strings.ToLower(trimmed)

	if statusCode == http.StatusUnauthorized ||
		strings.Contains(lower, "unauthenticated") ||
		strings.Contains(lower, "invalid authentication credentials") ||
		strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "token has been expired") ||
		strings.Contains(lower, "insufficient authentication scopes") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrAuthExpired, toolName, statusCode, trimmed)
	}

	if strings.Contains(lower, "serviceusage.services.use") ||
		strings.Contains(lower, "roles/serviceusage.serviceusageconsumer") ||
		strings.Contains(lower, "roles/mcp.tooluser") ||
		strings.Contains(lower, "requires a quota project") ||
		strings.Contains(lower, "has not been used in project") ||
		strings.Contains(lower, "it is disabled") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrMCPConfig, toolName, statusCode, trimmed)
	}

	if statusCode == http.StatusGatewayTimeout ||
		strings.Contains(lower, "deadline_exceeded") ||
		strings.Contains(lower, "deadline exceeded") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", errMCPDeadlineExceeded, toolName, statusCode, trimmed)
	}

	if statusCode == http.StatusTooManyRequests ||
		strings.Contains(lower, "resource_exhausted") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "abusive") ||
		strings.Contains(lower, "has been blocked") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrCircuitBreaker, toolName, statusCode, trimmed)
	}

	if strings.Contains(lower, "not eligible") ||
		strings.Contains(lower, "subscription") && strings.Contains(lower, "require") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrEntitlement, toolName, statusCode, trimmed)
	}

	if statusCode == http.StatusPreconditionFailed || strings.Contains(lower, "failed_precondition") {
		if strings.Contains(lower, "too many") ||
			strings.Contains(lower, "active runtime") ||
			strings.Contains(lower, "usage limit") ||
			strings.Contains(lower, "compute units") && strings.Contains(lower, "exhausted") ||
			strings.Contains(lower, "quota") && strings.Contains(lower, "exhausted") {
			return fmt.Errorf("%w: mcp %s (http %d): %s", ErrCircuitBreaker, toolName, statusCode, trimmed)
		}
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrPoolUnavailable, toolName, statusCode, trimmed)
	}

	if statusCode == http.StatusServiceUnavailable ||
		strings.Contains(lower, "unavailable") ||
		strings.Contains(lower, "no capacity") ||
		strings.Contains(lower, "cannot assign") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrPoolUnavailable, toolName, statusCode, trimmed)
	}

	if statusCode == http.StatusForbidden || strings.Contains(lower, "permission_denied") {
		return fmt.Errorf("%w: mcp %s (http %d): %s", ErrCircuitBreaker, toolName, statusCode, trimmed)
	}

	return fmt.Errorf("colab mcp %s failed (http %d): %s", toolName, statusCode, trimmed)
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func mcpVariantToCLIVariant(variant string) string {
	switch strings.ToUpper(strings.TrimSpace(variant)) {
	case "VARIANT_GPU":
		return "GPU"
	case "VARIANT_TPU":
		return "TPU"
	default:
		return "DEFAULT"
	}
}

func mcpShapeToCLIShape(shape string) string {
	switch strings.ToUpper(strings.TrimSpace(shape)) {
	case "SHAPE_HIGHMEM":
		return "HIGHMEM"
	default:
		return "STANDARD"
	}
}
