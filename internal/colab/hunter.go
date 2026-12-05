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

// WindowScheduler tracks 15-minute slot pacing and hard circuit-breaker latches for Colab probing.
type WindowScheduler struct {
	gridSec     float64
	minWaitSec  float64
	mu          sync.RWMutex
	windowIndex int
	nextWindow  time.Time
	tripped     bool
	tripReason  string
	probes      map[string]ProbeRecord
}

// NewWindowScheduler initializes a low-frequency 15-minute window coordinator matching colab_hub_b safety defaults.
func NewWindowScheduler(gridSec int) *WindowScheduler {
	if gridSec <= 0 {
		gridSec = 900
	}
	return &WindowScheduler{
		gridSec:    float64(gridSec),
		minWaitSec: 420.0,
		probes:     make(map[string]ProbeRecord),
	}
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
	if w.tripped {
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
	key := rec.GPU
	if rec.HighMem {
		key += ":hm"
	}
	w.probes[key] = rec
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
