package aifs

import "os"

// Config holds the AI filesystem server configuration.
type Config struct {
	ListenAddr      string        `json:"listen_addr"`
	DefaultModel    string        `json:"default_model"`
	Models          []ModelConfig `json:"models"`
	MaxSessions     int           `json:"max_sessions"`
	EnableKnowledge bool          `json:"enable_knowledge"`
	EnableTopology  bool          `json:"enable_topology"`
	// Seed120Cell populates the topology with the 120-cell polytope
	// (600 vertices, 1200 edges, 120 dodecahedral cells) at startup.
	Seed120Cell bool          `json:"seed_120cell"`
	Backend     BackendConfig `json:"backend"`
	// EmbedModel is the model for embed and rag. If empty, the first
	// embedding model the backend lists is used.
	EmbedModel string `json:"embed_model"`
	// StateFile, if set, is where sessions, the knowledge graph, the active
	// model and the lifecycle phase are saved after every change and
	// restored from by LoadState.
	StateFile string `json:"state_file"`
}

// BackendConfig locates the OpenAI-compatible LLM backend, normally
// `aichat --serve`. The API key is never stored in the config: only the
// name of the environment variable that holds it.
type BackendConfig struct {
	BaseURL   string `json:"base_url"`
	APIKeyEnv string `json:"api_key_env"`
}

// APIKey resolves the backend API key from the environment.
func (b BackendConfig) APIKey() string {
	if b.APIKeyEnv == "" {
		return ""
	}
	return os.Getenv(b.APIKeyEnv)
}

// DefaultConfig returns a sensible default configuration. Model names use
// aichat's "client:model" form, since aichat is the default backend.
func DefaultConfig() *Config {
	return &Config{
		ListenAddr:      ":5641",
		DefaultModel:    "claude:claude-sonnet-5-5",
		Models:          defaultModels(),
		MaxSessions:     0,
		EnableKnowledge: true,
		EnableTopology:  true,
		Seed120Cell:     true,
		Backend: BackendConfig{
			BaseURL:   "http://127.0.0.1:8000/v1",
			APIKeyEnv: "AIFS_API_KEY",
		},
	}
}

// defaultModels is only a fallback: SyncModels replaces it with whatever
// the backend actually serves.
func defaultModels() []ModelConfig {
	return []ModelConfig{
		{Name: "claude:claude-opus-5-5", Provider: "claude"},
		{Name: "claude:claude-sonnet-5-5", Provider: "claude"},
		{Name: "claude:claude-haiku-4-5-20251001", Provider: "claude"},
	}
}
