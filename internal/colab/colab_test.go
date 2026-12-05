package colab

import (
	"context"
	"errors"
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
