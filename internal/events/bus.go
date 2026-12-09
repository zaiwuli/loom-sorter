package events

import (
	"sync"

	"github.com/zaiwuli/loom-sorter/internal/id"
)

// Event represents a real-time SSE message.
type Event struct {
	Type    string `json:"type"`
	Time    string `json:"ts"`
	Payload any    `json:"payload,omitempty"`
}

// Bus is a non-blocking fan-out pub/sub event bus for SSE clients.
type Bus struct {
	mu   sync.RWMutex
	subs map[chan Event]struct{}
}

// NewBus creates a new event bus.
func NewBus() *Bus {
	return &Bus{subs: make(map[chan Event]struct{})}
}

// Subscribe registers a subscriber channel and returns an unsubscribe closure.
func (b *Bus) Subscribe(buf int) (<-chan Event, func()) {
	if buf <= 0 {
		buf = 64
	}
	ch := make(chan Event, buf)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish broadcasts an event to all subscribers without blocking slow consumers.
func (b *Bus) Publish(eventType string, payload any) {
	ev := Event{
		Type:    eventType,
		Time:    id.NowUTC(),
		Payload: payload,
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}
