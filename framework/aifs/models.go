package aifs

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// ModelConfig describes an available LLM model.
type ModelConfig struct {
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	MaxTokens int    `json:"max_tokens"`
	// Type is "chat" (or empty), "embedding" or "reranker".
	Type string `json:"type,omitempty"`
}

// ModelRegistry tracks available models.
type ModelRegistry struct {
	mu     sync.RWMutex
	models map[string]ModelConfig
	active string
}

func NewModelRegistry() *ModelRegistry {
	return &ModelRegistry{models: make(map[string]ModelConfig)}
}

func (r *ModelRegistry) Register(m ModelConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.models[m.Name] = m
	if r.active == "" {
		r.active = m.Name
	}
}

func (r *ModelRegistry) Get(name string) (ModelConfig, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.models[name]
	return m, ok
}

func (r *ModelRegistry) Active() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.active
}

func (r *ModelRegistry) SetActive(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.models[name]; !ok {
		return fmt.Errorf("model %q not found", name)
	}
	r.active = name
	return nil
}

// Replace swaps the whole registry, keeping the active model when it is
// still present and otherwise activating the first new one.
func (r *ModelRegistry) Replace(models []ModelConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.models = make(map[string]ModelConfig, len(models))
	for _, m := range models {
		r.models[m.Name] = m
	}
	if _, ok := r.models[r.active]; !ok {
		r.active = ""
		if len(models) > 0 {
			r.active = models[0].Name
		}
	}
}

func (r *ModelRegistry) List() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.models))
	for name := range r.models {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		m := r.models[name]
		marker := " "
		if name == r.active {
			marker = "*"
		}
		fmt.Fprintf(&b, "%s %-30s %-12s %d\n", marker, m.Name, m.Provider, m.MaxTokens)
	}
	return b.String()
}
