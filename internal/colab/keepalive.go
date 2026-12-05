package colab

import (
	"context"
	"sync"
	"time"
)

// SafeKeepaliveCLI structurally restricts keepalive loops to read/heartbeat operations only.
// Destructive actions such as StopSession are intentionally absent from this interface.
type SafeKeepaliveCLI interface {
	Sessions(ctx context.Context) ([]SessionInfo, error)
	ListDir(ctx context.Context, sessionName, remotePath string) (string, error)
	ExecCode(ctx context.Context, sessionName, pythonCode string, timeoutSec int) (string, error)
}

// KeepaliveState tracks dual-channel probe telemetry for a single active Colab session.
type KeepaliveState struct {
	Session             string    `json:"session"`
	State               string    `json:"state"` // INIT | OK | DEGRADED | LOST
	LastLSAt            time.Time `json:"last_ls_at,omitempty"`
	LastExecAt          time.Time `json:"last_exec_at,omitempty"`
	LastAttemptAt       time.Time `json:"last_attempt_at,omitempty"`
	LSOKCount           int       `json:"ls_ok_count"`
	ExecOKCount         int       `json:"exec_ok_count"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	LostStreak          int       `json:"lost_streak"`
	LastError           string    `json:"last_error,omitempty"`
}

// KeepaliveConfig controls heartbeat intervals, degraded retry cadence, and loss confirmation thresholds.
type KeepaliveConfig struct {
	LSPath                string
	LSInterval            time.Duration
	ExecInterval          time.Duration
	DegradedRetryInterval time.Duration
	LostConfirmations     int
}

// KeepaliveSupervisor manages safe dual-channel (`ls` + `exec`) keepalives for Colab sessions.
type KeepaliveSupervisor struct {
	cli    SafeKeepaliveCLI
	cfg    KeepaliveConfig
	nowFn  func() time.Time
	mu     sync.RWMutex
	states map[string]KeepaliveState
}

// NewKeepaliveSupervisor constructs a KeepaliveSupervisor over SafeKeepaliveCLI.
func NewKeepaliveSupervisor(cli SafeKeepaliveCLI, cfg KeepaliveConfig) *KeepaliveSupervisor {
	if cfg.LSPath == "" {
		cfg.LSPath = "/content"
	}
	if cfg.LSInterval <= 0 {
		cfg.LSInterval = 3 * time.Minute
	}
	if cfg.ExecInterval <= 0 {
		cfg.ExecInterval = 15 * time.Minute
	}
	if cfg.DegradedRetryInterval <= 0 {
		cfg.DegradedRetryInterval = 30 * time.Second
	}
	if cfg.LostConfirmations <= 0 {
		cfg.LostConfirmations = 2
	}
	return &KeepaliveSupervisor{
		cli:    cli,
		cfg:    cfg,
		nowFn:  time.Now,
		states: make(map[string]KeepaliveState),
	}
}

// Snapshot returns current keepalive telemetry for a session.
func (k *KeepaliveSupervisor) Snapshot(session string) (KeepaliveState, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	st, ok := k.states[session]
	return st, ok
}

// AllSnapshots returns copies of all tracked session keepalive states.
func (k *KeepaliveSupervisor) AllSnapshots() map[string]KeepaliveState {
	k.mu.RLock()
	defer k.mu.RUnlock()
	out := make(map[string]KeepaliveState, len(k.states))
	for name, st := range k.states {
		out[name] = st
	}
	return out
}

// Forget removes a session after explicit external release.
func (k *KeepaliveSupervisor) Forget(session string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.states, session)
}

// Tick evaluates due probes (`ls` and/or `exec`) for one session and confirms any apparent disappearance against `colab sessions`.
// In DEGRADED state, probes automatically accelerate to DegradedRetryInterval (30s default) so transient proxy hiccups recover quickly.
func (k *KeepaliveSupervisor) Tick(ctx context.Context, session string, forceExec bool) KeepaliveState {
	now := k.nowFn()
	k.mu.Lock()
	st, ok := k.states[session]
	if !ok {
		st = KeepaliveState{Session: session, State: "INIT"}
	}
	var dueLS, dueExec bool
	if forceExec {
		dueLS = true
		dueExec = true
	} else {
		switch st.State {
		case "LOST":
			if !st.LastAttemptAt.IsZero() && now.Sub(st.LastAttemptAt) < 5*time.Minute {
				k.mu.Unlock()
				return st
			}
			dueLS = true
			dueExec = true
		case "DEGRADED":
			due := st.LastAttemptAt.IsZero() || now.Sub(st.LastAttemptAt) >= k.cfg.DegradedRetryInterval
			dueLS = due
			dueExec = due
		default:
			dueLS = st.LastLSAt.IsZero() || now.Sub(st.LastLSAt) >= k.cfg.LSInterval
			dueExec = st.LastExecAt.IsZero() || now.Sub(st.LastExecAt) >= k.cfg.ExecInterval
		}
	}
	k.mu.Unlock()

	if !dueLS && !dueExec {
		return st
	}

	var failed bool
	var errMsg string

	if dueLS {
		if _, err := k.cli.ListDir(ctx, session, k.cfg.LSPath); err != nil {
			failed = true
			errMsg = err.Error()
		} else {
			st.LastLSAt = now
			st.LSOKCount++
		}
	}

	if dueExec {
		if _, err := k.cli.ExecCode(ctx, session, "print('KEEPALIVE_OK', flush=True)", 45); err != nil {
			failed = true
			errMsg = err.Error()
		} else {
			st.LastExecAt = now
			st.ExecOKCount++
		}
	}

	st.LastAttemptAt = now

	if !failed {
		st.State = "OK"
		st.ConsecutiveFailures = 0
		st.LostStreak = 0
		st.LastError = ""
	} else {
		st.ConsecutiveFailures++
		st.LastError = errMsg
		present, checkErr := k.sessionPresentOnServer(ctx, session)
		if checkErr == nil && !present {
			st.LostStreak++
		} else if checkErr == nil && present {
			st.LostStreak = 0
		}
		if st.LostStreak >= k.cfg.LostConfirmations {
			st.State = "LOST"
		} else {
			st.State = "DEGRADED"
		}
	}

	k.mu.Lock()
	k.states[session] = st
	k.mu.Unlock()
	return st
}

func (k *KeepaliveSupervisor) sessionPresentOnServer(ctx context.Context, session string) (bool, error) {
	list, err := k.cli.Sessions(ctx)
	if err != nil {
		return false, err
	}
	for _, item := range list {
		if item.Name == session {
			return true, nil
		}
	}
	return false, nil
}
