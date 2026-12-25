package colab

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ReauthStatus describes the live Colab OAuth credential state and any in-flight browser flow.
type ReauthStatus struct {
	Status    string `json:"status"` // ok | expired | awaiting_code | unconfigured | error
	AuthMode  string `json:"auth_mode"`
	AuthURL   string `json:"auth_url,omitempty"`
	Message   string `json:"message,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// InteractiveProcess models an interactive subprocess controlled via stdin/stdout (mockable in tests).
type InteractiveProcess interface {
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	Stdin() io.WriteCloser
	Wait() error
	Kill() error
}

// ProcessStarter spawns interactive subprocesses for Colab OAuth flows.
type ProcessStarter interface {
	Start(ctx context.Context, bin string, args []string, extraEnv []string) (InteractiveProcess, error)
}

type execProcessStarter struct{}

type execProcess struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr io.ReadCloser
	stdin  io.WriteCloser
}

func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *execProcess) Stderr() io.ReadCloser { return p.stderr }
func (p *execProcess) Stdin() io.WriteCloser  { return p.stdin }
func (p *execProcess) Wait() error            { return p.cmd.Wait() }
func (p *execProcess) Kill() error {
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Kill()
	}
	return nil
}

func (execProcessStarter) Start(ctx context.Context, bin string, args []string, extraEnv []string) (InteractiveProcess, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Environ(), extraEnv...)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, stdout: stdout, stderr: stderr, stdin: stdin}, nil
}

// ReauthUsageClient abstracts Colab usage/config lookup needed by ReauthManager.
type ReauthUsageClient interface {
	Usage(ctx context.Context) (UsageInfo, error)
	AuthMode() string
	ResolvePythonInterpreter() string
}

// remoteOAuthFlowPyScript uses colab_cli's own OAuth client and remote copy-paste redirect
// so headless/web users can click the Google consent URL and paste back the authorization code.
const remoteOAuthFlowPyScript = `import json, os, sys
from importlib import resources
from google_auth_oauthlib.flow import InstalledAppFlow
from colab_cli.auth import PUBLIC_SCOPES, REMOTE_REDIRECT_URI, _save_token_to_keyring

cfg_path = os.path.expanduser("~/.colab-cli-oauth-config.json")
if os.path.exists(cfg_path):
    with open(cfg_path, "r", encoding="utf-8") as f:
        client_config = json.load(f)
else:
    client_config = json.loads(resources.files("colab_cli").joinpath("oauth_config.json").read_text())

flow = InstalledAppFlow.from_client_config(client_config, PUBLIC_SCOPES)
flow.redirect_uri = REMOTE_REDIRECT_URI
auth_url, _ = flow.authorization_url(prompt="consent", token_usage="remote")
print("AUTH_URL=" + auth_url, flush=True)

code = sys.stdin.readline().strip()
if not code:
    print("EMPTY_CODE", file=sys.stderr, flush=True)
    raise SystemExit(2)

flow.fetch_token(code=code)
_save_token_to_keyring(flow.credentials.to_json())
print("AUTH_DONE", flush=True)`

// ReauthManager coordinates web-driven Google OAuth re-authentication for colab-cli.
type ReauthManager struct {
	cli     ReauthUsageClient
	window  *WindowScheduler
	starter ProcessStarter
	ttl     time.Duration
	nowFn   func() time.Time

	mu          sync.Mutex
	status      ReauthStatus
	activeProc  InteractiveProcess
	cancelProc  context.CancelFunc
	waitDoneCh  chan error
	errTailBuf  *strings.Builder
	expiresAt   time.Time
}

// NewReauthManager constructs a Web Re-Auth coordinator over an existing CLIClient and WindowScheduler.
func NewReauthManager(cli ReauthUsageClient, window *WindowScheduler, opts ...func(*ReauthManager)) *ReauthManager {
	mode := "oauth2"
	if cli != nil {
		mode = cli.AuthMode()
	}
	m := &ReauthManager{
		cli:     cli,
		window:  window,
		starter: execProcessStarter{},
		ttl:     5 * time.Minute,
		nowFn:   time.Now,
		status: ReauthStatus{
			Status:   "ok",
			AuthMode: mode,
		},
	}
	if cli == nil {
		m.status.Status = "unconfigured"
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// WithProcessStarter overrides subprocess spawning (primarily for unit tests).
func WithProcessStarter(starter ProcessStarter) func(*ReauthManager) {
	return func(m *ReauthManager) {
		if starter != nil {
			m.starter = starter
		}
	}
}

// SyncFromError updates reauth and window states when another CLI call hits ErrAuthExpired.
func (m *ReauthManager) SyncFromError(err error) {
	if err == nil {
		return
	}
	if m.window != nil {
		m.window.MarkAuthExpired(err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.Status != "awaiting_code" {
		m.status.Status = "expired"
		m.status.Message = err.Error()
	}
}

// MarkHealthy clears any expired flag when a normal `colab usage` succeeds.
func (m *ReauthManager) MarkHealthy() {
	if m.window != nil {
		m.window.ClearAuthExpired()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.Status == "expired" || m.status.Status == "error" {
		m.status.Status = "ok"
		m.status.Message = ""
	}
}

// Status returns current Colab OAuth health, syncing any active window expiry or flow timeout.
func (m *ReauthManager) Status() ReauthStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.Status == "awaiting_code" && !m.expiresAt.IsZero() && m.nowFn().After(m.expiresAt) {
		m.cleanupActiveLocked()
		m.status.Status = "expired"
		m.status.AuthURL = ""
		m.status.ExpiresAt = ""
		m.status.Message = "OAuth authorization flow timed out after 5m; restart to get a fresh URL"
	}
	if m.window != nil && m.status.Status == "ok" {
		if exp, msg := m.window.AuthStatus(); exp {
			m.status.Status = "expired"
			m.status.Message = msg
		}
	}
	return m.status
}

func (m *ReauthManager) cleanupActiveLocked() {
	if m.cancelProc != nil {
		m.cancelProc()
		m.cancelProc = nil
	}
	if m.activeProc != nil {
		_ = m.activeProc.Kill()
		m.activeProc = nil
	}
	m.waitDoneCh = nil
	m.expiresAt = time.Time{}
}

// Start launches the remote Google OAuth consent flow and extracts the clickable authorization URL.
// When force=false and current credentials already pass `colab usage`, returns Status="ok" immediately.
func (m *ReauthManager) Start(ctx context.Context, force bool) (ReauthStatus, error) {
	if m.cli == nil {
		return ReauthStatus{Status: "unconfigured"}, fmt.Errorf("colab CLI not configured")
	}
	if m.cli.AuthMode() == "adc" {
		st := ReauthStatus{
			Status:   "expired",
			AuthMode: "adc",
			Message:  "Run `gcloud auth application-default login --scopes=openid,https://www.googleapis.com/auth/cloud-platform,https://www.googleapis.com/auth/userinfo.email,https://www.googleapis.com/auth/colaboratory` on the host.",
		}
		m.mu.Lock()
		m.status = st
		m.mu.Unlock()
		return st, fmt.Errorf("adc mode requires gcloud host login: %s", st.Message)
	}

	if !force {
		if _, err := m.cli.Usage(ctx); err == nil {
			m.MarkHealthy()
			return m.Status(), nil
		}
	}

	m.mu.Lock()
	m.cleanupActiveLocked()
	procCtx, cancel := context.WithTimeout(context.Background(), m.ttl)
	pyBin := m.cli.ResolvePythonInterpreter()
	proc, err := m.starter.Start(procCtx, pyBin, []string{"-c", remoteOAuthFlowPyScript}, []string{"PYTHONUNBUFFERED=1"})
	if err != nil {
		cancel()
		m.status = ReauthStatus{Status: "error", AuthMode: m.cli.AuthMode(), Message: err.Error()}
		m.mu.Unlock()
		return m.status, fmt.Errorf("start colab oauth flow: %w", err)
	}

	urlCh := make(chan string, 1)
	waitCh := make(chan error, 1)
	errBuf := &strings.Builder{}
	var errMu sync.Mutex

	go func() {
		sc := bufio.NewScanner(proc.Stdout())
		sc.Buffer(make([]byte, 0, 8192), 65536)
		sentURL := false
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !sentURL && strings.HasPrefix(line, "AUTH_URL=") {
				urlCh <- strings.TrimPrefix(line, "AUTH_URL=")
				sentURL = true
			} else if strings.HasPrefix(line, "https://accounts.google.com/") && !sentURL {
				urlCh <- line
				sentURL = true
			}
		}
	}()

	go func() {
		raw, _ := io.ReadAll(proc.Stderr())
		if len(raw) > 0 {
			errMu.Lock()
			errBuf.Write(raw)
			errMu.Unlock()
		}
		waitCh <- proc.Wait()
	}()

	m.activeProc = proc
	m.cancelProc = cancel
	m.waitDoneCh = waitCh
	m.errTailBuf = errBuf
	m.expiresAt = m.nowFn().Add(m.ttl)
	m.mu.Unlock()

	select {
	case url := <-urlCh:
		m.mu.Lock()
		m.status = ReauthStatus{
			Status:    "awaiting_code",
			AuthMode:  m.cli.AuthMode(),
			AuthURL:   url,
			Message:   "Open the Google URL, approve access, and paste the authorization code.",
			ExpiresAt: m.expiresAt.UTC().Format(time.RFC3339),
		}
		out := m.status
		m.mu.Unlock()
		return out, nil

	case waitErr := <-waitCh:
		m.mu.Lock()
		errMu.Lock()
		detail := strings.TrimSpace(errBuf.String())
		errMu.Unlock()
		m.cleanupActiveLocked()
		msg := fmt.Sprintf("colab oauth helper exited early: %v (%s)", waitErr, detail)
		m.status = ReauthStatus{Status: "error", AuthMode: m.cli.AuthMode(), Message: msg}
		m.mu.Unlock()
		return m.status, fmt.Errorf("%s", msg)

	case <-ctx.Done():
		m.mu.Lock()
		m.cleanupActiveLocked()
		m.status = ReauthStatus{Status: "expired", AuthMode: m.cli.AuthMode(), Message: ctx.Err().Error()}
		m.mu.Unlock()
		return m.status, ctx.Err()
	}
}

// Complete submits the user's pasted authorization code to the awaiting OAuth subprocess and verifies `colab usage`.
func (m *ReauthManager) Complete(ctx context.Context, code string) (UsageInfo, error) {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return UsageInfo{}, fmt.Errorf("authorization code is required")
	}

	m.mu.Lock()
	proc := m.activeProc
	waitCh := m.waitDoneCh
	errBuf := m.errTailBuf
	if proc == nil || waitCh == nil {
		m.mu.Unlock()
		return UsageInfo{}, fmt.Errorf("no active Colab OAuth flow; call /auth/start first")
	}
	if !m.expiresAt.IsZero() && m.nowFn().After(m.expiresAt) {
		m.cleanupActiveLocked()
		m.status.Status = "expired"
		m.mu.Unlock()
		return UsageInfo{}, fmt.Errorf("OAuth flow expired; restart to get a fresh authorization URL")
	}
	m.mu.Unlock()

	stdin := proc.Stdin()
	if _, err := io.WriteString(stdin, trimmed+"\n"); err != nil {
		return UsageInfo{}, fmt.Errorf("write code to oauth helper: %w", err)
	}
	_ = stdin.Close()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		return UsageInfo{}, ctx.Err()
	}

	m.mu.Lock()
	detail := ""
	if errBuf != nil {
		detail = strings.TrimSpace(errBuf.String())
	}
	if m.cancelProc != nil {
		m.cancelProc()
		m.cancelProc = nil
	}
	m.activeProc = nil
	m.waitDoneCh = nil
	m.expiresAt = time.Time{}

	if waitErr != nil {
		msg := fmt.Sprintf("colab oauth exchange failed: %v (%s)", waitErr, detail)
		m.status = ReauthStatus{Status: "error", AuthMode: m.cli.AuthMode(), Message: msg}
		m.mu.Unlock()
		return UsageInfo{}, fmt.Errorf("%s", msg)
	}
	m.mu.Unlock()

	if inv, ok := m.cli.(interface{ InvalidateMCPToken() }); ok {
		inv.InvalidateMCPToken()
	}

	usage, err := m.cli.Usage(ctx)
	if err != nil {
		m.SyncFromError(err)
		return UsageInfo{}, fmt.Errorf("reauth completed but colab usage still failing: %w", err)
	}

	if m.window != nil {
		m.window.ClearAuthExpired()
	}
	m.mu.Lock()
	m.status = ReauthStatus{
		Status:   "ok",
		AuthMode: m.cli.AuthMode(),
		Message:  fmt.Sprintf("Authenticated (balance %.2f CU)", usage.BalanceCU),
	}
	m.mu.Unlock()
	return usage, nil
}
