package pms

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

var ErrUnknownProvider = errors.New("pms: unknown provider")

type MapRegistry struct {
	mu       sync.RWMutex
	adapters map[string]PMSAdapter
}

var _ Registry = (*MapRegistry)(nil)

func NewRegistry(adapters ...PMSAdapter) *MapRegistry {
	r := &MapRegistry{adapters: make(map[string]PMSAdapter, len(adapters))}
	for _, adapter := range adapters {
		r.Register(adapter)
	}
	return r
}

func (r *MapRegistry) Register(adapter PMSAdapter) {
	if adapter == nil {
		return
	}
	provider := strings.TrimSpace(adapter.Provider())
	if provider == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adapters == nil {
		r.adapters = make(map[string]PMSAdapter)
	}
	r.adapters[provider] = adapter
}

func (r *MapRegistry) Get(provider string) (PMSAdapter, error) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return nil, fmt.Errorf("%w: empty provider", ErrUnknownProvider)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	adapter, ok := r.adapters[provider]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownProvider, provider)
	}
	return adapter, nil
}

func (r *MapRegistry) Providers() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	providers := make([]string, 0, len(r.adapters))
	for provider := range r.adapters {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	return providers
}
