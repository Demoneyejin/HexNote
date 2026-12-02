package server

import "sync"

// EventBus distributes backend events to both the Wails frontend runtime (when running
// in GUI mode) and any connected WebSocket clients (UE embedded tab, external browser, etc.).
type EventBus struct {
	mu          sync.RWMutex
	wailsEmit   func(event string, data any)
	subscribers map[uint64]func(event string, data any)
	nextID      uint64
}

func NewEventBus() *EventBus {
	return &EventBus{
		subscribers: make(map[uint64]func(event string, data any)),
	}
}

// SetWailsEmitter configures the Wails runtime event emitter (nil in headless mode).
func (b *EventBus) SetWailsEmitter(fn func(event string, data any)) {
	b.mu.Lock()
	b.wailsEmit = fn
	b.mu.Unlock()
}

// Subscribe registers a listener that receives all emitted events and returns an unsubscribe func.
func (b *EventBus) Subscribe(fn func(event string, data any)) func() {
	b.mu.Lock()
	id := b.nextID
	b.nextID++
	b.subscribers[id] = fn
	b.mu.Unlock()

	return func() {
		b.mu.Lock()
		delete(b.subscribers, id)
		b.mu.Unlock()
	}
}

// Emit broadcasts event and data to Wails (if active) and all subscribed WebSocket listeners.
func (b *EventBus) Emit(event string, data any) {
	b.mu.RLock()
	wailsFn := b.wailsEmit
	subs := make([]func(string, any), 0, len(b.subscribers))
	for _, fn := range b.subscribers {
		subs = append(subs, fn)
	}
	b.mu.RUnlock()

	if wailsFn != nil {
		wailsFn(event, data)
	}
	for _, fn := range subs {
		fn(event, data)
	}
}
