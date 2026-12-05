package colab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// Anti-risk-control domain errors classified from `colab` CLI output.
var (
	ErrCircuitBreaker  = errors.New("colab: circuit breaker triggered (401/403/412/429)")
	ErrEntitlement     = errors.New("colab: account lacks entitlement for requested accelerator")
	ErrPoolUnavailable = errors.New("colab: accelerator pool unavailable (503/timeout)")
	ErrPacingBlocked   = errors.New("colab: minimum probe gap not yet elapsed")
)

var (
	balanceRe = regexp.MustCompile(`Current balance:\s*([0-9]+(?:\.[0-9]+)?)`)
	rateRe    = regexp.MustCompile(`Usage rate:\s*([0-9]+(?:\.[0-9]+)?)`)
	activeRe  = regexp.MustCompile(`Active assignments:\s*(\d+)`)
	sessionRe = regexp.MustCompile(`^\[([^\]]+)\]\s+([^\s|]+)\s*\|\s*Hardware:\s*([^|]+)\|\s*Shape:\s*([^|]+)\|\s*Variant:\s*(.+)$`)
	breakerRe = regexp.MustCompile(`(?i)(TooManyAssignmentsError|Allocation refused|Precondition Failed|Too Many Requests|Unauthorized|Forbidden|abusive|has been blocked|\b(401|403|412|429)\b)`)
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

// CLIClient wraps ONLY the official `colab` CLI binary for zero-spoof personal operation.
type CLIClient struct {
	bin            string
	auth           string
	sessionsConfig string
	minProbeGap    time.Duration
	runner         CommandRunner
	nowFn          func() time.Time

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

// WithMinProbeGap sets minimum spacing between consecutive `colab new` calls.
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

// NewCLIClient constructs an official `colab` CLI wrapper.
func NewCLIClient(bin, auth, sessionsConfig string, opts ...CLIOption) *CLIClient {
	if strings.TrimSpace(bin) == "" {
		bin = "colab"
	}
	c := &CLIClient{
		bin:            strings.TrimSpace(bin),
		auth:           strings.TrimSpace(auth),
		sessionsConfig: strings.TrimSpace(sessionsConfig),
		minProbeGap:    12 * time.Second,
		runner:         ExecCommandRunner{},
		nowFn:          time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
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
	if breakerRe.MatchString(combined) {
		return UsageInfo{}, fmt.Errorf("%w: %s", ErrCircuitBreaker, combined)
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
	if breakerRe.MatchString(combined) {
		return nil, fmt.Errorf("%w: %s", ErrCircuitBreaker, combined)
	}
	if err != nil {
		return nil, fmt.Errorf("colab sessions failed: %w (%s)", err, combined)
	}
	var sessions []SessionInfo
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

// CreateSession requests one GPU runtime through official `colab new` while enforcing anti-risk-control pacing.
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

	if breakerRe.MatchString(combined) {
		return SessionInfo{}, fmt.Errorf("%w: %s", ErrCircuitBreaker, combined)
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
