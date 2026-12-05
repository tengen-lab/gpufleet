package fleet

import (
	"sync"
	"time"
)

const defaultEventCap = 500

// EventBus stores recent fleet events in a ring buffer and fans out live events to SSE subscribers.
type EventBus struct {
	mu      sync.RWMutex
	cap     int
	nextID  int64
	events  []FleetEvent
	subs    map[uint64]chan FleetEvent
	nextSub uint64
	nowFn   func() time.Time
}

// NewEventBus constructs a thread-safe EventBus.
func NewEventBus(capacity int) *EventBus {
	if capacity <= 0 {
		capacity = defaultEventCap
	}
	return &EventBus{
		cap:   capacity,
		subs:  make(map[uint64]chan FleetEvent),
		nowFn: time.Now,
	}
}

// Publish appends an event to the ring buffer and notifies active subscribers without blocking.
func (b *EventBus) Publish(kind, provider, nodeID, slotID, level, message, detail string) FleetEvent {
	b.mu.Lock()
	b.nextID++
	if level == "" {
		level = "info"
	}
	ev := FleetEvent{
		ID:       b.nextID,
		TS:       utcISO(b.nowFn()),
		Kind:     kind,
		Provider: provider,
		NodeID:   nodeID,
		SlotID:   slotID,
		Level:    level,
		Message:  message,
		Detail:   detail,
	}
	b.events = append(b.events, ev)
	if len(b.events) > b.cap {
		drop := len(b.events) - b.cap
		b.events = append([]FleetEvent(nil), b.events[drop:]...)
	}
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.Unlock()
	return ev
}

// Recent returns a copy of buffered events ordered oldest to newest.
func (b *EventBus) Recent() []FleetEvent {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]FleetEvent, len(b.events))
	copy(out, b.events)
	return out
}

// Subscribe creates a buffered listener channel and returns its unsubscribe handle.
func (b *EventBus) Subscribe() (uint64, <-chan FleetEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextSub++
	id := b.nextSub
	ch := make(chan FleetEvent, 64)
	b.subs[id] = ch
	return id, ch
}

// Unsubscribe closes and removes a subscriber channel.
func (b *EventBus) Unsubscribe(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ch, ok := b.subs[id]; ok {
		delete(b.subs, id)
		close(ch)
	}
}
