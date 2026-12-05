package colab

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeRunCall struct {
	bin      string
	args     []string
	extraEnv []string
	stdin    string
}

type fakeRunner struct {
	calls []fakeRunCall
	fn    func(call fakeRunCall) (string, string, error)
}

func (f *fakeRunner) Run(_ context.Context, bin string, args []string, extraEnv []string, stdin string) (string, string, error) {
	call := fakeRunCall{bin: bin, args: append([]string(nil), args...), extraEnv: append([]string(nil), extraEnv...), stdin: stdin}
	f.calls = append(f.calls, call)
	return f.fn(call)
}

func TestCLIClientGlobalFlagOrderingAndUsageSessions(t *testing.T) {
	banner := "[colab] A new version of Colab CLI is available: 0.8.1 (current: 0.8.0)\n[colab] Run 'colab update' to update.\n[colab] To silence this check, set \"enable_update_check\": false\n\n"
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if len(c.args) < 5 || c.args[0] != "--auth" || c.args[2] != "--config" {
				t.Fatalf("expected global flags before subcommand, got %v", c.args)
			}
			hasNoRetries := false
			for _, e := range c.extraEnv {
				if e == "COLAB_CLI_ASSIGN_RETRIES=0" {
					hasNoRetries = true
				}
			}
			if !hasNoRetries {
				t.Fatalf("missing COLAB_CLI_ASSIGN_RETRIES=0 in env: %v", c.extraEnv)
			}
			switch c.args[4] {
			case "usage":
				return banner + "Current balance: 2006.72 compute units\nUsage rate: 5.46/hr\nActive assignments: 2\n", "", nil
			case "sessions":
				return banner + "[hub-xq-l4-2] gpu-l4-s-abc | Hardware: L4 | Shape: Standard | Variant: GPU\n[?] gpu-a100-s-orphan | Hardware: A100 | Shape: High-RAM | Variant: GPU\n", "", nil
			}
			return "", "", nil
		},
	}

	cli := NewCLIClient("colab", "oauth2", "/tmp/sessions.json", WithRunner(runner), WithMinProbeGap(0))
	u, err := cli.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.BalanceCU != 2006.72 || u.RateCUPerHr != 5.46 || u.ActiveAssignments != 2 {
		t.Fatalf("unexpected UsageInfo: %+v", u)
	}

	sess, err := cli.Sessions(context.Background())
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(sess) != 2 || sess[0].Name != "hub-xq-l4-2" || sess[0].Orphan || !sess[1].Orphan {
		t.Fatalf("unexpected Sessions output: %+v", sess)
	}
}

func TestCreateSessionHighMemOmissionBreakerAndPacing(t *testing.T) {
	now := time.Unix(1700000000, 0)
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if c.args[0] == "new" && len(c.args) >= 5 && c.args[4] == "L4" {
				for _, a := range c.args {
					if a == "--high-mem" {
						t.Fatalf("L4 must never pass --high-mem: %v", c.args)
					}
				}
				return "", "[colab] Creating session... Service Unavailable", errors.New("exit status 1")
			}
			if c.args[0] == "new" && len(c.args) >= 5 && c.args[4] == "A100" {
				return "", "[colab] Allocation refused (precondition failed). TooManyAssignmentsError", errors.New("exit status 1")
			}
			return "[colab] Session READY.", "", nil
		},
	}

	cli := NewCLIClient("colab", "", "", WithRunner(runner), WithMinProbeGap(12*time.Second), WithNowFunc(func() time.Time { return now }))

	_, err := cli.CreateSession(context.Background(), CreateSessionRequest{SessionName: "s1", GPU: "L4", HighMem: true})
	if !errors.Is(err, ErrPoolUnavailable) {
		t.Fatalf("expected ErrPoolUnavailable, got %v", err)
	}

	// Second call 5s later must be blocked by pacing gate before invoking colab binary.
	now = now.Add(5 * time.Second)
	_, err = cli.CreateSession(context.Background(), CreateSessionRequest{SessionName: "s2", GPU: "A100"})
	if !errors.Is(err, ErrPacingBlocked) {
		t.Fatalf("expected ErrPacingBlocked, got %v", err)
	}

	// After 15s total, A100 triggers 412 circuit breaker.
	now = now.Add(10 * time.Second)
	_, err = cli.CreateSession(context.Background(), CreateSessionRequest{SessionName: "s2", GPU: "A100", HighMem: true})
	if !errors.Is(err, ErrCircuitBreaker) {
		t.Fatalf("expected ErrCircuitBreaker, got %v", err)
	}
}

func TestKeepaliveSupervisorStructuralSafetyAndLostDetection(t *testing.T) {
	// Ensure SafeKeepaliveCLI interface structurally excludes StopSession.
	ifaceType := reflect.TypeOf((*SafeKeepaliveCLI)(nil)).Elem()
	for i := range ifaceType.NumMethod() {
		name := ifaceType.Method(i).Name
		if strings.Contains(strings.ToLower(name), "stop") || strings.Contains(strings.ToLower(name), "unassign") {
			t.Fatalf("SafeKeepaliveCLI must never expose %q", name)
		}
	}

	serverHasSession := true
	execErr := error(nil)
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			switch c.args[0] {
			case "ls":
				if !serverHasSession {
					return "", "not found", errors.New("exit 1")
				}
				return "sample_data/\n", "", nil
			case "exec":
				if execErr != nil {
					return "", "timeout", execErr
				}
				return "KEEPALIVE_OK\n", "", nil
			case "sessions":
				if serverHasSession {
					return "[l4-1] ep-1 | Hardware: L4 | Shape: Standard | Variant: GPU\n", "", nil
				}
				return "[colab] No active sessions found on server.\n", "", nil
			}
			t.Fatalf("unexpected subcommand called by keepalive: %v", c.args)
			return "", "", nil
		},
	}

	cli := NewCLIClient("colab", "", "", WithRunner(runner), WithMinProbeGap(0))
	sup := NewKeepaliveSupervisor(cli, KeepaliveConfig{
		LSInterval:        3 * time.Minute,
		ExecInterval:      15 * time.Minute,
		LostConfirmations: 2,
	})
	now := time.Unix(1700000000, 0)
	sup.nowFn = func() time.Time { return now }

	st := sup.Tick(context.Background(), "l4-1", false)
	if st.State != "OK" || st.LSOKCount != 1 || st.ExecOKCount != 1 {
		t.Fatalf("unexpected initial keepalive state: %+v", st)
	}

	// Simulate VM gone on server across 2 checks -> DEGRADED then LOST.
	serverHasSession = false
	execErr = errors.New("timeout")
	now = now.Add(4 * time.Minute)
	st = sup.Tick(context.Background(), "l4-1", false)
	if st.State != "DEGRADED" || st.LostStreak != 1 {
		t.Fatalf("expected DEGRADED streak 1, got %+v", st)
	}
	now = now.Add(4 * time.Minute)
	st = sup.Tick(context.Background(), "l4-1", false)
	if st.State != "LOST" || st.LostStreak != 2 {
		t.Fatalf("expected LOST streak 2, got %+v", st)
	}
}

func TestAuthExpiredVsBreakerAndWindowExhausted(t *testing.T) {
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if c.args[0] == "usage" {
				return "", "To authorize colab-cli, visit this URL in any browser:\nEOF when reading a line", errors.New("exit 1")
			}
			return "", "Allocation refused. 403 Forbidden", errors.New("exit 1")
		},
	}
	cli := NewCLIClient("colab", "", "", WithRunner(runner), WithMinProbeGap(0))
	if _, err := cli.Usage(context.Background()); !errors.Is(err, ErrAuthExpired) || errors.Is(err, ErrCircuitBreaker) {
		t.Fatalf("expected ErrAuthExpired only, got %v", err)
	}

	ws := NewWindowScheduler(900)
	ws.MarkExhausted("G4", false)
	if !ws.IsExhaustedInWindow("G4", false) {
		t.Fatalf("expected G4 marked exhausted in current window")
	}
	ws.AdvanceWindow(time.Unix(1700000000, 0), 24)
	if ws.IsExhaustedInWindow("G4", false) {
		t.Fatalf("expected G4 exhaustion reset on next window")
	}

	ws.MarkAuthExpired("oauth expired")
	if ws.AllowWindow(time.Unix(1700005000, 0)) {
		t.Fatalf("AllowWindow must be false while authExpired")
	}
	ws.ClearAuthExpired()
	if !ws.AllowWindow(time.Unix(1700005000, 0)) {
		t.Fatalf("AllowWindow should recover after ClearAuthExpired")
	}
}

func TestAdoptOrphanSession(t *testing.T) {
	var ranPython bool
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			if len(c.args) > 0 && c.args[len(c.args)-1] == "sessions" {
				return "[?] gpu-a100-ep | Hardware: A100 | Shape: High-RAM | Variant: GPU\n", "", nil
			}
			if len(c.args) > 1 && c.args[0] == "-c" {
				ranPython = true
				return `ADOPTED:{"name":"slot-learner-colab","endpoint":"gpu-a100-ep","hardware":"A100","machine_shape":"HIGH_RAM","variant":"GPU"}` + "\n", "", nil
			}
			return "", "", nil
		},
	}
	cli := NewCLIClient("colab", "oauth2", "/tmp/sessions.json", WithRunner(runner), WithMinProbeGap(0))
	sess, err := cli.AdoptOrphanSession(context.Background(), "slot-learner-colab", []string{"G4", "A100"})
	if err != nil || !ranPython || sess == nil {
		t.Fatalf("AdoptOrphanSession failed: sess=%+v ranPy=%v err=%v", sess, ranPython, err)
	}
	if sess.Name != "slot-learner-colab" || sess.Hardware != "A100" || sess.Orphan {
		t.Fatalf("unexpected adopted SessionInfo: %+v", sess)
	}
}

func TestKeepaliveDegradedFast30sRetry(t *testing.T) {
	failNow := true
	runner := &fakeRunner{
		fn: func(c fakeRunCall) (string, string, error) {
			switch c.args[0] {
			case "ls":
				if failNow {
					return "", "proxy timeout", errors.New("exit 1")
				}
				return "/content/sample_data\n", "", nil
			case "exec":
				return "KEEPALIVE_OK\n", "", nil
			case "sessions":
				return "[l4-1] ep-1 | Hardware: L4 | Shape: Standard | Variant: GPU\n", "", nil
			}
			return "", "", nil
		},
	}
	now := time.Unix(1700000000, 0)
	cli := NewCLIClient("colab", "", "", WithRunner(runner), WithMinProbeGap(0))
	sup := NewKeepaliveSupervisor(cli, KeepaliveConfig{
		LSInterval:            3 * time.Minute,
		ExecInterval:          15 * time.Minute,
		DegradedRetryInterval: 30 * time.Second,
	})
	sup.nowFn = func() time.Time { return now }

	// First failure while session is present on server -> DEGRADED.
	st := sup.Tick(context.Background(), "l4-1", false)
	if st.State != "DEGRADED" || st.LostStreak != 0 {
		t.Fatalf("expected DEGRADED with LostStreak 0, got %+v", st)
	}

	// At +20s (< 30s), should NOT hit CLI again.
	callsBefore := len(runner.calls)
	now = now.Add(20 * time.Second)
	sup.Tick(context.Background(), "l4-1", false)
	if len(runner.calls) != callsBefore {
		t.Fatalf("expected no retry before 30s degraded interval")
	}

	// At +35s (>= 30s), recovers immediately to OK.
	failNow = false
	now = now.Add(15 * time.Second)
	st = sup.Tick(context.Background(), "l4-1", false)
	if st.State != "OK" {
		t.Fatalf("expected fast recovery to OK at >=30s, got %+v", st)
	}
}

type fakeInteractiveProc struct {
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	done    chan error
}

func newFakeInteractiveProc() *fakeInteractiveProc {
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	inR, inW := io.Pipe()
	p := &fakeInteractiveProc{
		stdoutR: outR, stdoutW: outW,
		stderrR: errR, stderrW: errW,
		stdinR: inR, stdinW: inW,
		done: make(chan error, 1),
	}
	go func() {
		_, _ = io.WriteString(outW, "AUTH_URL=https://accounts.google.com/o/oauth2/auth?mock=1\n")
		buf := make([]byte, 128)
		n, err := inR.Read(buf)
		_ = errW.Close()
		_ = outW.Close()
		if err != nil && n == 0 {
			p.done <- err
			return
		}
		p.done <- nil
	}()
	return p
}

func (p *fakeInteractiveProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeInteractiveProc) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeInteractiveProc) Stdin() io.WriteCloser  { return p.stdinW }
func (p *fakeInteractiveProc) Wait() error            { return <-p.done }
func (p *fakeInteractiveProc) Kill() error            { _ = p.stdinW.Close(); return nil }

type fakeStarter struct{}

func (fakeStarter) Start(context.Context, string, []string, []string) (InteractiveProcess, error) {
	return newFakeInteractiveProc(), nil
}

type fakeReauthUsageClient struct{ healthy bool }

func (f *fakeReauthUsageClient) AuthMode() string                 { return "oauth2" }
func (f *fakeReauthUsageClient) ResolvePythonInterpreter() string { return "python3" }
func (f *fakeReauthUsageClient) Usage(context.Context) (UsageInfo, error) {
	if !f.healthy {
		return UsageInfo{}, ErrAuthExpired
	}
	return UsageInfo{BalanceCU: 1999.5, RateCUPerHr: 2.73, ActiveAssignments: 1}, nil
}

func TestReauthManagerStartAndComplete(t *testing.T) {
	uc := &fakeReauthUsageClient{healthy: false}
	ws := NewWindowScheduler(900)
	ws.MarkAuthExpired("expired")

	mgr := NewReauthManager(uc, ws, WithProcessStarter(fakeStarter{}))
	st, err := mgr.Start(context.Background(), false)
	if err != nil || st.Status != "awaiting_code" || !strings.Contains(st.AuthURL, "accounts.google.com") {
		t.Fatalf("Start reauth failed: st=%+v err=%v", st, err)
	}

	uc.healthy = true
	usage, err := mgr.Complete(context.Background(), "4/mock-auth-code")
	if err != nil || usage.BalanceCU != 1999.5 {
		t.Fatalf("Complete reauth failed: usage=%+v err=%v", usage, err)
	}
	if exp, _ := ws.AuthStatus(); exp || mgr.Status().Status != "ok" {
		t.Fatalf("expected auth cleared after Complete, status=%+v", mgr.Status())
	}
}
