package registry

import "sync"

// registryLimiter limits the number of concurrent checks per registry.
type registryLimiter struct {
	mu    sync.Mutex
	limit int
	slots map[string]chan struct{}
}

func newRegistryLimiter(limit int) *registryLimiter {
	return &registryLimiter{limit: limit, slots: map[string]chan struct{}{}}
}

func (l *registryLimiter) acquire(registry string) (release func()) {
	if l == nil {
		return func() {}
	}

	l.mu.Lock()
	slots, ok := l.slots[registry]
	if !ok {
		slots = make(chan struct{}, l.limit)
		l.slots[registry] = slots
	}
	l.mu.Unlock()

	slots <- struct{}{}
	return func() { <-slots }
}
