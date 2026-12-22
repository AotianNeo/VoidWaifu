package agent

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

const defaultSubscriberBuffer = 64

// LiveEvent represents a real-time UI synchronization event published over the EventBus.
type LiveEvent struct {
	Type      string   `json:"type"`                // "resource.changed" or "ui.action"
	Timestamp string   `json:"timestamp"`
	Resources []string `json:"resources,omitempty"` // e.g. ["characters", "worlds", "settings", "chats", "presets", "rooms", "sync", "pocketagent"]
	Action    string   `json:"action,omitempty"`    // for ui.action: "navigate", "select_character", "select_room", "select_world", "select_preset", "set_theme", "set_language"
	Payload   any      `json:"payload,omitempty"`
}

// EventBus fans out live UI synchronization events to active subscribers without blocking writers.
type EventBus struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[uint64]chan LiveEvent
	closed bool
}

// NewEventBus creates a ready-to-use live UI EventBus.
func NewEventBus() *EventBus {
	return &EventBus{
		subs: make(map[uint64]chan LiveEvent),
	}
}

// Subscribe registers a new event listener and returns a receive-only channel along with
// an idempotent cancel function that unregisters and closes the channel.
func (b *EventBus) Subscribe() (<-chan LiveEvent, func()) {
	if b == nil {
		closed := make(chan LiveEvent)
		close(closed)
		return closed, func() {}
	}

	ch := make(chan LiveEvent, defaultSubscriberBuffer)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	b.nextID++
	id := b.nextID
	if b.subs == nil {
		b.subs = make(map[uint64]chan LiveEvent)
	}
	b.subs[id] = ch
	b.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			if existing, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(existing)
			}
			b.mu.Unlock()
		})
	}

	return ch, cancel
}

// Publish broadcasts ev to all current subscribers using non-blocking sends so slow clients
// never stall API writes or agent execution.
func (b *EventBus) Publish(ev LiveEvent) {
	if b == nil {
		return
	}

	if strings.TrimSpace(ev.Timestamp) == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if len(ev.Resources) > 0 {
		copied := make([]string, len(ev.Resources))
		copy(copied, ev.Resources)
		ev.Resources = copied
	}

	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Drop event for saturated slow consumer rather than blocking writers.
		}
	}
}

// Close terminates all active subscriber channels immediately so long-lived SSE
// handlers unblock and exit without stalling server shutdown.
func (b *EventBus) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for id, ch := range b.subs {
		delete(b.subs, id)
		close(ch)
	}
}

// SubscriberCount reports the current number of active subscribers.
func (b *EventBus) SubscriberCount() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// ResourcesForAPIPath maps a mutating POST /api/v1/* path to the affected UI resource slices.
// Non-POST methods and read-only POST endpoints return nil.
func ResourcesForAPIPath(method, apiPath string) []string {
	if !strings.EqualFold(strings.TrimSpace(method), http.MethodPost) {
		return nil
	}

	p := strings.TrimSpace(apiPath)
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	p = strings.ToLower(strings.TrimRight(p, "/"))
	if !strings.HasPrefix(p, "/api/v1/") {
		return nil
	}

	// Read-only POST scan endpoints do not mutate stored lorebooks.
	if p == "/api/v1/worldinfo/scan" || p == "/api/v1/worlds/scan" {
		return nil
	}

	switch {
	case matchesAPIPrefix(p, "/api/v1/characters"):
		return []string{"characters"}
	case matchesAPIPrefix(p, "/api/v1/chats"):
		return []string{"chats"}
	case matchesAPIPrefix(p, "/api/v1/worldinfo"), matchesAPIPrefix(p, "/api/v1/worlds"):
		return []string{"worlds"}
	case matchesAPIPrefix(p, "/api/v1/presets"):
		return []string{"presets"}
	case matchesAPIPrefix(p, "/api/v1/rooms"):
		return []string{"rooms"}
	case matchesAPIPrefix(p, "/api/v1/settings"):
		return []string{"settings"}
	case matchesAPIPrefix(p, "/api/v1/secrets"):
		return []string{"secrets"}
	case matchesAPIPrefix(p, "/api/v1/sync"):
		return []string{"sync"}
	case matchesAPIPrefix(p, "/api/v1/pocketagent"):
		return []string{"pocketagent"}
	case matchesAPIPrefix(p, "/api/v1/extensions"), matchesAPIPrefix(p, "/api/v1/server-plugins"):
		return []string{"extensions"}
	default:
		return nil
	}
}

func matchesAPIPrefix(normalizedPath, prefix string) bool {
	return normalizedPath == prefix || strings.HasPrefix(normalizedPath, prefix+"/")
}
