package colab

import (
	"math"
	"sync"
	"time"
)

// ProbeRecord summarizes the most recent `colab new` attempt for a GPU tier.
type ProbeRecord struct {
	GPU         string    `json:"gpu"`
	HighMem     bool      `json:"high_mem"`
	LastProbeAt time.Time `json:"last_probe_at"`
	LastOutcome string    `json:"last_outcome"`
	ElapsedMS   int64     `json:"elapsed_ms"`
}

// WindowScheduler tracks 15-minute slot pacing, per-window pool exhaustion, and auth/breaker latches.
type WindowScheduler struct {
	gridSec        float64
	minWaitSec     float64
	mu             sync.RWMutex
	windowIndex    int
	nextWindow     time.Time
	tripped        bool
	tripReason     string
	authExpired    bool
	authMessage    string
	probes         map[string]ProbeRecord
	exhaustedInWin map[string]int
}

// NewWindowScheduler initializes a low-frequency 15-minute window coordinator matching colab_hub_b safety defaults.
func NewWindowScheduler(gridSec int) *WindowScheduler {
	if gridSec <= 0 {
		gridSec = 900
	}
	return &WindowScheduler{
		gridSec:        float64(gridSec),
		minWaitSec:     420.0,
		probes:         make(map[string]ProbeRecord),
		exhaustedInWin: make(map[string]int),
	}
}

func tierKey(gpu string, highMem bool) string {
	if highMem {
		return gpu + ":hm"
	}
	return gpu
}

// NextBoundaryTarget computes the next probe window slightly past a 15-minute UTC boundary (+offsetSec).
func (w *WindowScheduler) NextBoundaryTarget(now time.Time, jitterOffsetSec float64) time.Time {
	if jitterOffsetSec < 15.0 {
		jitterOffsetSec = 24.0
	}
	nowSec := float64(now.Unix())
	base := math.Ceil((nowSec-45.0)/w.gridSec) * w.gridSec
	for base+18.0-nowSec < w.minWaitSec {
		base += w.gridSec
	}
	return time.Unix(int64(base+jitterOffsetSec), 0).UTC()
}

// AllowWindow reports whether the scheduler can run a probe cycle now.
func (w *WindowScheduler) AllowWindow(now time.Time) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.tripped || w.authExpired {
		return false
	}
	return w.nextWindow.IsZero() || !now.Before(w.nextWindow)
}

// AdvanceWindow increments the window counter and arms the next window deadline.
func (w *WindowScheduler) AdvanceWindow(now time.Time, jitterOffsetSec float64) (int, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.windowIndex++
	w.nextWindow = w.NextBoundaryTarget(now, jitterOffsetSec)
	return w.windowIndex, w.nextWindow
}

// MarkExhausted records that a GPU tier returned 503 during the current probe window.
func (w *WindowScheduler) MarkExhausted(gpu string, highMem bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.exhaustedInWin[tierKey(gpu, highMem)] = w.windowIndex
}

// IsExhaustedInWindow returns true if a GPU tier already hit 503 in the active window.
func (w *WindowScheduler) IsExhaustedInWindow(gpu string, highMem bool) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	recorded, exists := w.exhaustedInWin[tierKey(gpu, highMem)]
	return exists && recorded == w.windowIndex
}

// MarkAuthExpired halts probes due to expired Google OAuth credentials (separate from circuit breaker).
func (w *WindowScheduler) MarkAuthExpired(reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.authExpired = true
	w.authMessage = reason
}

// ClearAuthExpired re-enables Colab window probing after successful OAuth re-authentication.
func (w *WindowScheduler) ClearAuthExpired() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.authExpired = false
	w.authMessage = ""
}

// AuthStatus reports whether Colab CLI credentials are flagged as expired.
func (w *WindowScheduler) AuthStatus() (expired bool, reason string) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.authExpired, w.authMessage
}

// TripBreaker halts further automated Colab assignment calls until explicitly reset by the operator.
func (w *WindowScheduler) TripBreaker(reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tripped = true
	w.tripReason = reason
}

// ResetBreaker clears a circuit breaker trip after the operator resolves quota/rate limits.
func (w *WindowScheduler) ResetBreaker() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tripped = false
	w.tripReason = ""
}

// RecordProbe stores the latest outcome per GPU tier for observability.
func (w *WindowScheduler) RecordProbe(rec ProbeRecord) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.probes[tierKey(rec.GPU, rec.HighMem)] = rec
}

// Status returns current window index, next scheduled probe time, circuit breaker status, and probe map.
func (w *WindowScheduler) Status() (windowIdx int, nextWindow time.Time, tripped bool, reason string, probes []ProbeRecord) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	probes = make([]ProbeRecord, 0, len(w.probes))
	for _, p := range w.probes {
		probes = append(probes, p)
	}
	return w.windowIndex, w.nextWindow, w.tripped, w.tripReason, probes
}
