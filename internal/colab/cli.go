package colab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CommandRunner abstracts subprocess execution so unit tests can verify exact `colab` CLI invocations.
type CommandRunner interface {
	Run(ctx context.Context, bin string, args []string, extraEnv []string, stdin string) (stdout, stderr string, err error)
}

// ExecCommandRunner executes the official `colab` CLI binary via os/exec.
type ExecCommandRunner struct{}

// Run spawns `bin` with isolated extraEnv and captures stdout/stderr separately.
func (ExecCommandRunner) Run(ctx context.Context, bin string, args []string, extraEnv []string, stdin string) (string, string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Environ(), extraEnv...)
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// UsageInfo holds parsed CU quota from `colab usage`.
type UsageInfo struct {
	BalanceCU         float64 `json:"balance_cu"`
	RateCUPerHr       float64 `json:"rate_cu_per_hr"`
	ActiveAssignments int     `json:"active_assignments"`
}

// SessionInfo captures one server assignment line from `colab sessions`.
type SessionInfo struct {
	Name         string `json:"name"`
	Endpoint     string `json:"endpoint"`
	Hardware     string `json:"hardware"`
	MachineShape string `json:"machine_shape"`
	Variant      string `json:"variant"`
	Orphan       bool   `json:"orphan"`
}

// CreateSessionRequest specifies official `colab new` flags.
type CreateSessionRequest struct {
	SessionName string
	GPU         string
	HighMem     bool
}

// Anti-risk-control and authentication domain errors classified from `colab` CLI output.
var (
	ErrCircuitBreaker  = errors.New("colab: circuit breaker triggered (403/412/429)")
	ErrAuthExpired     = errors.New("colab: google oauth credentials expired or missing")
	ErrEntitlement     = errors.New("colab: account lacks entitlement for requested accelerator")
	ErrPoolUnavailable = errors.New("colab: accelerator pool unavailable (503/timeout)")
	ErrPacingBlocked   = errors.New("colab: minimum probe gap not yet elapsed")
)

var (
	balanceRe     = regexp.MustCompile(`Current balance:\s*([0-9]+(?:\.[0-9]+)?)`)
	rateRe        = regexp.MustCompile(`Usage rate:\s*([0-9]+(?:\.[0-9]+)?)`)
	activeRe      = regexp.MustCompile(`Active assignments:\s*(\d+)`)
	sessionRe     = regexp.MustCompile(`^\[([^\]]+)\]\s+([^\s|]+)\s*\|\s*Hardware:\s*([^|]+)\|\s*Shape:\s*([^|]+)\|\s*Variant:\s*(.+)$`)
	authExpiredRe = regexp.MustCompile(`(?i)(To authorize colab-cli|Enter the authorization code|RefreshError|invalid_grant|No valid default credentials|token has been expired or revoked|\b401\b|Unauthorized|EOF when reading a line)`)
	breakerRe     = regexp.MustCompile(`(?i)(TooManyAssignmentsError|Allocation refused|Precondition Failed|Too Many Requests|Forbidden|abusive|has been blocked|\b(403|412|429)\b)`)
)

// highMemSingleShapeAccel matches accelerators in colab-cli's HIGH_MEM_ONLY_ACCELERATORS set.
func isSingleShapeAccelerator(gpu string) bool {
	switch strings.ToUpper(strings.TrimSpace(gpu)) {
	case "L4", "V5E1", "V6E1":
		return true
	default:
		return false
	}
}

// StripUpdateBanner removes colab-cli's daily update check banner from captured output.
func StripUpdateBanner(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[colab] A new version of Colab CLI") ||
			strings.HasPrefix(trim, "[colab] Run 'colab update'") ||
			strings.HasPrefix(trim, "[colab] To silence this check") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// CLIClient wraps ONLY the official `colab` CLI binary for zero-spoof personal operation,
// optionally pairing Google's official remote Colab MCP (`colaboratory.googleapis.com/mcp`) for runtime provisioning.
type CLIClient struct {
	bin             string
	auth            string
	sessionsConfig  string
	provisionMode   string
	mcp             *MCPClient
	minProbeGap     time.Duration
	adoptRetryDelay time.Duration
	runner          CommandRunner
	nowFn           func() time.Time
	sleepFn         func(context.Context, time.Duration) error

	mu        sync.Mutex
	lastProbe time.Time
}

// CLIOption configures a CLIClient.
type CLIOption func(*CLIClient)

// WithRunner injects a custom CommandRunner (e.g. for deterministic testing).
func WithRunner(r CommandRunner) CLIOption {
	return func(c *CLIClient) {
		if r != nil {
			c.runner = r
		}
	}
}

// WithMinProbeGap sets minimum spacing between consecutive `colab new` / MCP `create_runtime` calls.
func WithMinProbeGap(d time.Duration) CLIOption {
	return func(c *CLIClient) {
		if d >= 0 {
			c.minProbeGap = d
		}
	}
}

// WithNowFunc overrides the clock for tests.
func WithNowFunc(fn func() time.Time) CLIOption {
	return func(c *CLIClient) {
		if fn != nil {
			c.nowFn = fn
		}
	}
}

// WithSleepFunc overrides retry delays (primarily for tests).
func WithSleepFunc(fn func(context.Context, time.Duration) error) CLIOption {
	return func(c *CLIClient) {
		if fn != nil {
			c.sleepFn = fn
		}
	}
}

// WithAdoptRetryDelay sets the wait interval between post-MCP orphan adoption attempts.
func WithAdoptRetryDelay(d time.Duration) CLIOption {
	return func(c *CLIClient) {
		if d >= 0 {
			c.adoptRetryDelay = d
		}
	}
}

// WithProvisionMode configures how runtimes are provisioned: "auto" (default), "cli", "mcp", or "mcp_then_cli".
func WithProvisionMode(mode string) CLIOption {
	return func(c *CLIClient) {
		if m := strings.ToLower(strings.TrimSpace(mode)); m != "" {
			c.provisionMode = m
		}
	}
}

// WithMCPClient attaches an explicit official Colab MCP client for runtime provisioning.
func WithMCPClient(m *MCPClient) CLIOption {
	return func(c *CLIClient) {
		c.mcp = m
	}
}

// WithMCPQuotaProject enables Google's official remote Colab MCP client using this CLIClient's OAuth keyring credentials.
func WithMCPQuotaProject(project, endpoint string) CLIOption {
	return func(c *CLIClient) {
		proj := strings.TrimSpace(project)
		if proj == "" {
			return
		}
		var opts []MCPOption
		if strings.TrimSpace(endpoint) != "" {
			opts = append(opts, WithMCPEndpoint(endpoint))
		}
		if c.nowFn != nil {
			opts = append(opts, WithMCPNowFunc(c.nowFn))
		}
		c.mcp = NewMCPClient(proj, NewCLIAccessTokenProvider(c), opts...)
	}
}

// NewCLIClient constructs an official `colab` CLI wrapper.
func NewCLIClient(bin, auth, sessionsConfig string, opts ...CLIOption) *CLIClient {
	if strings.TrimSpace(bin) == "" {
		bin = "colab"
	}
	c := &CLIClient{
		bin:             strings.TrimSpace(bin),
		auth:            strings.TrimSpace(auth),
		sessionsConfig:  strings.TrimSpace(sessionsConfig),
		provisionMode:   ProvisionModeAuto,
		minProbeGap:     12 * time.Second,
		adoptRetryDelay: 1500 * time.Millisecond,
		runner:          ExecCommandRunner{},
		nowFn:           time.Now,
		sleepFn:         sleepCtx,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// EffectiveProvisionMode resolves "auto" into the active provisioning mode ("mcp", "mcp_then_cli", or "cli").
func (c *CLIClient) EffectiveProvisionMode() string {
	mode := strings.ToLower(strings.TrimSpace(c.provisionMode))
	switch mode {
	case ProvisionModeCLI:
		return ProvisionModeCLI
	case ProvisionModeMCP:
		return ProvisionModeMCP
	case ProvisionModeMCPThenCLI:
		return ProvisionModeMCPThenCLI
	default:
		if c.mcp != nil && c.mcp.Configured() {
			return ProvisionModeMCP
		}
		return ProvisionModeCLI
	}
}

// ChannelName describes the active Colab control channel for observability and UI display.
func (c *CLIClient) ChannelName() string {
	switch c.EffectiveProvisionMode() {
	case ProvisionModeMCP:
		if c.mcp != nil && c.mcp.Configured() {
			return "colab-mcp+cli"
		}
	case ProvisionModeMCPThenCLI:
		if c.mcp != nil && c.mcp.Configured() {
			return "colab-mcp+cli"
		}
	}
	return "colab-cli"
}

// MCPQuotaProject returns the configured GCP quota project for Colab MCP, if any.
func (c *CLIClient) MCPQuotaProject() string {
	if c.mcp == nil {
		return ""
	}
	return c.mcp.QuotaProject()
}

// InvalidateMCPToken drops any cached MCP OAuth access token after re-authentication.
func (c *CLIClient) InvalidateMCPToken() {
	if c.mcp != nil {
		c.mcp.InvalidateToken()
	}
}

// ListRuntimeSpecs queries available Colab runtime specs via the official remote MCP server.
func (c *CLIClient) ListRuntimeSpecs(ctx context.Context) ([]RuntimeSpec, error) {
	if c.mcp == nil || !c.mcp.Configured() {
		return nil, fmt.Errorf("%w: set COLAB_MCP_PROJECT to query Colab MCP runtime specs", ErrMCPConfig)
	}
	return c.mcp.ListRuntimeSpecsFresh(ctx)
}

// Bin returns the configured `colab` binary name or path.
func (c *CLIClient) Bin() string { return c.bin }

// AuthMode returns the configured authentication strategy ("oauth2" or "adc").
func (c *CLIClient) AuthMode() string {
	if c.auth == "" {
		return "oauth2"
	}
	return c.auth
}

// SessionsConfig returns the custom session store path, if any.
func (c *CLIClient) SessionsConfig() string { return c.sessionsConfig }

// Runner returns the underlying CommandRunner.
func (c *CLIClient) Runner() CommandRunner { return c.runner }

func classifyCLIError(combined string) error {
	if authExpiredRe.MatchString(combined) {
		return fmt.Errorf("%w: %s", ErrAuthExpired, combined)
	}
	if breakerRe.MatchString(combined) {
		return fmt.Errorf("%w: %s", ErrCircuitBreaker, combined)
	}
	return nil
}

// ResolvePythonInterpreter locates the Python interpreter from `c.bin`'s shebang, defaulting to python3.
func (c *CLIClient) ResolvePythonInterpreter() string {
	binPath, err := exec.LookPath(c.bin)
	if err != nil {
		return "python3"
	}
	f, err := os.Open(binPath)
	if err != nil {
		return "python3"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#!") {
			shebang := strings.TrimSpace(strings.TrimPrefix(line, "#!"))
			fields := strings.Fields(shebang)
			if len(fields) > 0 {
				if fields[0] == "/usr/bin/env" && len(fields) > 1 {
					return fields[1]
				}
				return fields[0]
			}
		}
	}
	return "python3"
}

// buildArgs places colab global options strictly BEFORE the subcommand per colab-cli Typer rules.
func (c *CLIClient) buildArgs(subcmd ...string) []string {
	var args []string
	if c.auth != "" {
		args = append(args, "--auth", c.auth)
	}
	if c.sessionsConfig != "" {
		args = append(args, "--config", c.sessionsConfig)
	}
	return append(args, subcmd...)
}

func (c *CLIClient) defaultEnv(extra ...string) []string {
	env := []string{
		"COLAB_CLI_ASSIGN_RETRIES=0",
		"PYTHONUNBUFFERED=1",
	}
	return append(env, extra...)
}

func (c *CLIClient) runSubcmd(ctx context.Context, stdin string, subcmd ...string) (string, string, error) {
	args := c.buildArgs(subcmd...)
	stdout, stderr, err := c.runner.Run(ctx, c.bin, args, c.defaultEnv(), stdin)
	return StripUpdateBanner(stdout), StripUpdateBanner(stderr), err
}

// Usage queries current compute unit balance, burn rate, and active assignments via `colab usage`.
func (c *CLIClient) Usage(ctx context.Context) (UsageInfo, error) {
	stdout, stderr, err := c.runSubcmd(ctx, "", "usage")
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if classified := classifyCLIError(combined); classified != nil {
		return UsageInfo{}, classified
	}
	if err != nil {
		return UsageInfo{}, fmt.Errorf("colab usage failed: %w (%s)", err, combined)
	}
	var out UsageInfo
	mBal := balanceRe.FindStringSubmatch(combined)
	mRate := rateRe.FindStringSubmatch(combined)
	mAct := activeRe.FindStringSubmatch(combined)
	if len(mBal) < 2 || len(mRate) < 2 || len(mAct) < 2 {
		return UsageInfo{}, fmt.Errorf("unexpected colab usage output: %q", combined)
	}
	out.BalanceCU, _ = strconv.ParseFloat(mBal[1], 64)
	out.RateCUPerHr, _ = strconv.ParseFloat(mRate[1], 64)
	out.ActiveAssignments, _ = strconv.Atoi(mAct[1])
	return out, nil
}

// Sessions lists server-side active assignments and local session mappings via `colab sessions`.
func (c *CLIClient) Sessions(ctx context.Context) ([]SessionInfo, error) {
	stdout, stderr, err := c.runSubcmd(ctx, "", "sessions")
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if classified := classifyCLIError(combined); classified != nil {
		return nil, classified
	}
	if err != nil {
		return nil, fmt.Errorf("colab sessions failed: %w (%s)", err, combined)
	}
	sessions := make([]SessionInfo, 0)
	for _, line := range strings.Split(stdout, "\n") {
		trim := strings.TrimSpace(line)
		m := sessionRe.FindStringSubmatch(trim)
		if len(m) != 6 {
			continue
		}
		name := strings.TrimSpace(m[1])
		sessions = append(sessions, SessionInfo{
			Name:         name,
			Endpoint:     strings.TrimSpace(m[2]),
			Hardware:     strings.TrimSpace(m[3]),
			MachineShape: strings.TrimSpace(m[4]),
			Variant:      strings.TrimSpace(m[5]),
			Orphan:       name == "?",
		})
	}
	return sessions, nil
}

const adoptOrphanPyScript = `import json, sys
from colab_cli.common import AuthProvider, state
from colab_cli.state import SessionState
cfg, session_name, allowed_raw, auth_mode = sys.argv[1], sys.argv[2], json.loads(sys.argv[3]), sys.argv[4]
prefer_ep = sys.argv[5].strip() if len(sys.argv) > 5 else ""
pref = {str(a).upper(): i for i, a in enumerate(allowed_raw)}
state.auth_provider = AuthProvider.ADC if auth_mode.lower() == "adc" else AuthProvider.OAUTH2
if cfg:
    state.config_path = cfg
local = state.store.list()
known_other = {s.endpoint for k, s in local.items() if k != session_name and s.endpoint}
assignments = state.client.list_assignments()
orphans = [
    a for a in assignments
    if a.endpoint not in known_other and (not pref or str(a.accelerator.value).upper() in pref)
]
if not orphans:
    print("NO_ORPHAN")
    raise SystemExit(0)
target = None
if prefer_ep:
    for a in orphans:
        if a.endpoint == prefer_ep or prefer_ep in str(a.endpoint):
            target = a
            break
if target is None:
    target = sorted(orphans, key=lambda a: pref.get(str(a.accelerator.value).upper(), 99))[0]
s = SessionState(
    name=session_name,
    token=target.runtime_proxy_info.token,
    url=target.runtime_proxy_info.url,
    endpoint=target.endpoint,
    token_expires_at=target.runtime_proxy_info.expires_at(),
    variant=target.variant.name,
    accelerator=target.accelerator.value,
    machine_shape=target.machine_shape.name,
)
state.store.add(s)
print("ADOPTED:" + json.dumps({
    "name": s.name,
    "endpoint": s.endpoint,
    "hardware": s.accelerator,
    "machine_shape": s.machine_shape,
    "variant": s.variant,
}))`

const registerSessionPyScript = `import json, sys
from colab_cli.common import AuthProvider, state
from colab_cli.state import SessionState
cfg, auth_mode, raw_payload = sys.argv[1], sys.argv[2], json.loads(sys.argv[3])
state.auth_provider = AuthProvider.ADC if auth_mode.lower() == "adc" else AuthProvider.OAUTH2
if cfg:
    state.config_path = cfg
s = SessionState(
    name=raw_payload["name"],
    token=raw_payload["token"],
    url=raw_payload["url"],
    endpoint=raw_payload["endpoint"],
    token_expires_at=raw_payload.get("token_expires_at") or None,
    variant=raw_payload.get("variant") or "GPU",
    accelerator=raw_payload.get("accelerator") or "NONE",
    machine_shape=raw_payload.get("machine_shape") or "STANDARD",
)
state.store.add(s)
print("REGISTERED:" + json.dumps({
    "name": s.name,
    "endpoint": s.endpoint,
    "hardware": s.accelerator,
    "machine_shape": s.machine_shape,
    "variant": s.variant,
}))`

// AdoptOrphanSession binds any unassigned server runtime matching allowedGPUs into `sessionName`.
func (c *CLIClient) AdoptOrphanSession(ctx context.Context, sessionName string, allowedGPUs []string) (*SessionInfo, error) {
	return c.adoptOrphanSession(ctx, sessionName, allowedGPUs, "")
}

func (c *CLIClient) adoptOrphanSession(ctx context.Context, sessionName string, allowedGPUs []string, preferEndpoint string) (*SessionInfo, error) {
	if strings.TrimSpace(sessionName) == "" {
		return nil, fmt.Errorf("colab adopt: session name is required")
	}
	sessions, err := c.Sessions(ctx)
	if err != nil {
		return nil, err
	}
	allowedSet := make(map[string]bool, len(allowedGPUs))
	for _, g := range allowedGPUs {
		if u := strings.ToUpper(strings.TrimSpace(g)); u != "" {
			allowedSet[u] = true
		}
	}
	var hasMatchingOrphan bool
	for _, s := range sessions {
		if !s.Orphan {
			continue
		}
		if len(allowedSet) == 0 || allowedSet[strings.ToUpper(strings.TrimSpace(s.Hardware))] {
			hasMatchingOrphan = true
			break
		}
	}
	if !hasMatchingOrphan {
		return nil, nil
	}

	allowedJSON, _ := json.Marshal(allowedGPUs)
	pyBin := c.ResolvePythonInterpreter()
	pyArgs := []string{"-c", adoptOrphanPyScript, c.sessionsConfig, sessionName, string(allowedJSON), c.AuthMode()}
	if strings.TrimSpace(preferEndpoint) != "" {
		pyArgs = append(pyArgs, strings.TrimSpace(preferEndpoint))
	}
	stdout, stderr, err := c.runner.Run(
		ctx,
		pyBin,
		pyArgs,
		c.defaultEnv(),
		"",
	)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if classified := classifyCLIError(combined); classified != nil {
		return nil, classified
	}
	if err != nil {
		return nil, fmt.Errorf("colab adopt orphan (%s): %w (%s)", sessionName, err, combined)
	}
	for _, line := range strings.Split(stdout, "\n") {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "ADOPTED:") {
			continue
		}
		var payload struct {
			Name         string `json:"name"`
			Endpoint     string `json:"endpoint"`
			Hardware     string `json:"hardware"`
			MachineShape string `json:"machine_shape"`
			Variant      string `json:"variant"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(trim, "ADOPTED:")), &payload); err != nil {
			return nil, fmt.Errorf("parse adopted orphan payload: %w", err)
		}
		return &SessionInfo{
			Name:         payload.Name,
			Endpoint:     payload.Endpoint,
			Hardware:     payload.Hardware,
			MachineShape: payload.MachineShape,
			Variant:      payload.Variant,
			Orphan:       false,
		}, nil
	}
	return nil, nil
}

func (c *CLIClient) registerMCPRuntimeSession(ctx context.Context, sessionName string, rt MCPRuntime) (*SessionInfo, error) {
	if strings.TrimSpace(rt.ConnectionInfo.Token) == "" || strings.TrimSpace(rt.ConnectionInfo.URL) == "" {
		return nil, fmt.Errorf("mcp runtime %q missing connectionInfo", rt.Name)
	}
	endpoint := rt.RuntimeID()
	if endpoint == "" {
		endpoint = sessionName
	}
	payload := map[string]string{
		"name":             sessionName,
		"token":            rt.ConnectionInfo.Token,
		"url":              rt.ConnectionInfo.URL,
		"endpoint":         endpoint,
		"token_expires_at": rt.ConnectionInfo.ExpireTime,
		"variant":          mcpVariantToCLIVariant(rt.RuntimeSpec.Variant),
		"accelerator":      strings.ToUpper(strings.TrimSpace(rt.RuntimeSpec.Accelerator)),
		"machine_shape":    mcpShapeToCLIShape(rt.RuntimeSpec.Shape),
	}
	raw, _ := json.Marshal(payload)
	pyBin := c.ResolvePythonInterpreter()
	stdout, stderr, err := c.runner.Run(
		ctx,
		pyBin,
		[]string{"-c", registerSessionPyScript, c.sessionsConfig, c.AuthMode(), string(raw)},
		c.defaultEnv(),
		"",
	)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if classified := classifyCLIError(combined); classified != nil {
		return nil, classified
	}
	if err != nil {
		return nil, fmt.Errorf("register mcp runtime into colab store (%s): %w (%s)", sessionName, err, combined)
	}
	return &SessionInfo{
		Name:         sessionName,
		Endpoint:     endpoint,
		Hardware:     payload["accelerator"],
		MachineShape: payload["machine_shape"],
		Variant:      payload["variant"],
		Orphan:       false,
	}, nil
}

// CreateSession requests one GPU runtime while enforcing anti-risk-control pacing.
// Depending on ProvisionMode, it allocates via official Colab MCP (then adopts into `colab` CLI) or directly via `colab new`.
func (c *CLIClient) CreateSession(ctx context.Context, req CreateSessionRequest) (SessionInfo, error) {
	if strings.TrimSpace(req.SessionName) == "" {
		return SessionInfo{}, fmt.Errorf("colab new: session name is required")
	}

	c.mu.Lock()
	if !c.lastProbe.IsZero() && c.minProbeGap > 0 {
		elapsed := c.nowFn().Sub(c.lastProbe)
		if elapsed < c.minProbeGap {
			wait := c.minProbeGap - elapsed
			c.mu.Unlock()
			return SessionInfo{}, fmt.Errorf("%w: retry after %s", ErrPacingBlocked, wait.Round(time.Second))
		}
	}
	c.lastProbe = c.nowFn()
	c.mu.Unlock()

	mode := c.EffectiveProvisionMode()
	switch mode {
	case ProvisionModeMCP:
		return c.createSessionViaMCP(ctx, req)
	case ProvisionModeMCPThenCLI:
		if c.mcp != nil && c.mcp.Configured() {
			sess, err := c.createSessionViaMCP(ctx, req)
			if err == nil {
				return sess, nil
			}
			// Never double-hammer Colab with CLI when MCP already gave an authoritative pool/quota/auth decision.
			if errors.Is(err, ErrPoolUnavailable) || errors.Is(err, ErrCircuitBreaker) || errors.Is(err, ErrAuthExpired) || errors.Is(err, ErrEntitlement) {
				return SessionInfo{}, err
			}
		}
		return c.createSessionViaCLI(ctx, req)
	default:
		return c.createSessionViaCLI(ctx, req)
	}
}

func (c *CLIClient) createSessionViaMCP(ctx context.Context, req CreateSessionRequest) (SessionInfo, error) {
	if c.mcp == nil || !c.mcp.Configured() {
		return SessionInfo{}, fmt.Errorf("%w: COLAB_MCP_PROJECT is required when provision_mode=%q", ErrMCPConfig, c.EffectiveProvisionMode())
	}
	spec, err := c.mcp.ResolveSpec(ctx, req.GPU, req.HighMem)
	if err != nil {
		return SessionInfo{}, err
	}
	rt, err := c.mcp.CreateRuntime(ctx, spec)
	if err != nil {
		return SessionInfo{}, err
	}

	var allowed []string
	if accel := strings.ToUpper(strings.TrimSpace(spec.Accelerator)); accel != "" && accel != "NONE" {
		allowed = []string{accel}
	}
	preferEP := rt.RuntimeID()
	for attempt := 0; attempt < 3; attempt++ {
		if adopted, adoptErr := c.adoptOrphanSession(ctx, req.SessionName, allowed, preferEP); adoptErr == nil && adopted != nil {
			return *adopted, nil
		}
		if attempt < 2 && c.adoptRetryDelay > 0 {
			if err := c.sleepFn(ctx, c.adoptRetryDelay); err != nil {
				break
			}
		}
	}
	if reg, regErr := c.registerMCPRuntimeSession(ctx, req.SessionName, rt); regErr == nil && reg != nil {
		return *reg, nil
	}
	return SessionInfo{
		Name:         req.SessionName,
		Endpoint:     preferEP,
		Hardware:     strings.ToUpper(strings.TrimSpace(spec.Accelerator)),
		MachineShape: mcpShapeToCLIShape(spec.Shape),
		Variant:      mcpVariantToCLIVariant(spec.Variant),
	}, nil
}

func (c *CLIClient) createSessionViaCLI(ctx context.Context, req CreateSessionRequest) (SessionInfo, error) {
	sub := []string{"new", "-s", req.SessionName}
	if gpu := strings.ToUpper(strings.TrimSpace(req.GPU)); gpu != "" {
		sub = append(sub, "--gpu", gpu)
		if req.HighMem && !isSingleShapeAccelerator(gpu) {
			sub = append(sub, "--high-mem")
		}
	}

	stdout, stderr, err := c.runSubcmd(ctx, "", sub...)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if err == nil && (strings.Contains(stdout, "Session READY") || stdout != "") {
		sessions, sErr := c.Sessions(ctx)
		if sErr == nil {
			for _, s := range sessions {
				if s.Name == req.SessionName {
					return s, nil
				}
			}
		}
		return SessionInfo{
			Name:     req.SessionName,
			Hardware: strings.ToUpper(strings.TrimSpace(req.GPU)),
			Variant:  "GPU",
		}, nil
	}

	if classified := classifyCLIError(combined); classified != nil {
		return SessionInfo{}, classified
	}
	if strings.Contains(combined, "Backend rejected accelerator") || strings.Contains(combined, "may not have quota") {
		return SessionInfo{}, fmt.Errorf("%w: %s", ErrEntitlement, combined)
	}
	if strings.Contains(combined, "Service Unavailable") || strings.Contains(combined, "503") || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return SessionInfo{}, fmt.Errorf("%w: %s", ErrPoolUnavailable, combined)
	}
	return SessionInfo{}, fmt.Errorf("colab new failed: %w (%s)", err, combined)
}

// ListDir touches the remote Jupyter Contents channel (`colab ls`), refreshing VM liveness without touching kernels.
func (c *CLIClient) ListDir(ctx context.Context, sessionName, remotePath string) (string, error) {
	if strings.TrimSpace(remotePath) == "" {
		remotePath = "/content"
	}
	stdout, stderr, err := c.runSubcmd(ctx, "", "ls", "-s", sessionName, remotePath)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		if classified := classifyCLIError(combined); classified != nil {
			return combined, fmt.Errorf("colab ls (%s): %w", sessionName, classified)
		}
		return combined, fmt.Errorf("colab ls (%s): %w (%s)", sessionName, err, combined)
	}
	return stdout, nil
}

// ExecCode executes Python code on a Colab runtime (`colab exec`) via stdin, renewing proxy tokens & kernel liveness.
func (c *CLIClient) ExecCode(ctx context.Context, sessionName, pythonCode string, timeoutSec int) (string, error) {
	sub := []string{"exec", "-s", sessionName}
	if timeoutSec > 0 {
		sub = append(sub, "--timeout", strconv.Itoa(timeoutSec))
	}
	stdout, stderr, err := c.runSubcmd(ctx, pythonCode, sub...)
	combined := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		if classified := classifyCLIError(combined); classified != nil {
			return combined, fmt.Errorf("colab exec (%s): %w", sessionName, classified)
		}
		return combined, fmt.Errorf("colab exec (%s): %w (%s)", sessionName, err, combined)
	}
	return stdout, nil
}

// UploadFile transfers a local file into the Colab session via `colab upload`.
func (c *CLIClient) UploadFile(ctx context.Context, sessionName, localPath, remotePath string) error {
	stdout, stderr, err := c.runSubcmd(ctx, "", "upload", "-s", sessionName, localPath, remotePath)
	if err != nil {
		return fmt.Errorf("colab upload (%s): %w (%s)", sessionName, err, strings.TrimSpace(stdout+"\n"+stderr))
	}
	return nil
}

// StopSession explicitly terminates a Colab runtime via `colab stop`.
// Never exposed to KeepaliveSupervisor.
func (c *CLIClient) StopSession(ctx context.Context, sessionName string) error {
	stdout, stderr, err := c.runSubcmd(ctx, "", "stop", "-s", sessionName)
	if err != nil {
		return fmt.Errorf("colab stop (%s): %w (%s)", sessionName, err, strings.TrimSpace(stdout+"\n"+stderr))
	}
	return nil
}
