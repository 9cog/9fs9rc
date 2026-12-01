// Package aifs implements the AI Filesystem — a 9P server that exposes
// AI services, knowledge graphs, and organizational topology as files.
//
// This is the core of the 9cog framework, bridging:
//   - go9p (9P protocol)
//   - aichat (LLM providers)
//   - cogpwsh (knowledge graph)
//   - 120c (organizational topology)
//   - airc (rc shell integration)
package aifs

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server is the AI filesystem server that synthesizes all framework components.
type Server struct {
	mu       sync.RWMutex
	sessions map[uint64]*Session
	models   *ModelRegistry
	graph    *KnowledgeGraph
	topology *Topology
	config   *Config
	backend  Completer
	rag      RAG
	// embedModelName is the model used for embeddings.
	embedModelName string
	saveMu         sync.Mutex
	nextID         atomic.Uint64
}

// maxFacts bounds how many knowledge-graph facts accompany a question.
const maxFacts = 10

// ErrTooManySessions is returned when Config.MaxSessions is reached.
var ErrTooManySessions = errors.New("session limit reached")

// NewServer creates a new AI filesystem server with the given configuration.
func NewServer(cfg *Config) *Server {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	s := &Server{
		sessions: make(map[uint64]*Session),
		models:   NewModelRegistry(),
		graph:    NewKnowledgeGraph(),
		topology: NewTopology(),
		config:   cfg,
	}
	for _, m := range cfg.Models {
		s.models.Register(m)
	}
	if cfg.DefaultModel != "" {
		// A default the registry doesn't know is still usable: the backend
		// is the authority on model names.
		if _, ok := s.models.Get(cfg.DefaultModel); !ok {
			s.models.Register(ModelConfig{Name: cfg.DefaultModel})
		}
		_ = s.models.SetActive(cfg.DefaultModel)
	}
	if cfg.EnableTopology && cfg.Seed120Cell {
		s.topology.Seed120Cell()
	}
	s.embedModelName = cfg.EmbedModel
	if cfg.Backend.BaseURL != "" {
		s.backend = NewHTTPBackend(cfg.Backend.BaseURL, cfg.Backend.APIKey())
	}
	return s
}

// TopologyJSON returns the topology in the exchange format 120c reads.
func (s *Server) TopologyJSON() string { return s.topology.ExportJSON() }

// SetBackend replaces the LLM backend (nil disables it).
func (s *Server) SetBackend(c Completer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backend = c
}

func (s *Server) completer() Completer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.backend
}

// SyncModels replaces the model registry with the models the backend
// serves, keeping the active model if the backend still offers it.
func (s *Server) SyncModels(ctx context.Context) error {
	lister, ok := s.completer().(interface {
		ListModels(context.Context) ([]ModelConfig, error)
	})
	if !ok {
		return ErrNoBackend
	}
	all, err := lister.ListModels(ctx)
	if err != nil {
		return err
	}
	// Only chat models belong in the registry sessions choose from; the
	// first embedding model serves embed and rag unless one is configured.
	var chat []ModelConfig
	embed := ""
	for _, m := range all {
		switch m.Type {
		case "", "chat":
			chat = append(chat, m)
		case "embedding":
			if embed == "" {
				embed = m.Name
			}
		}
	}
	if len(chat) == 0 {
		return errors.New("backend serves no chat models")
	}
	s.models.Replace(chat)
	if s.config.EmbedModel == "" && embed != "" {
		s.mu.Lock()
		s.embedModelName = embed
		s.mu.Unlock()
	}
	return nil
}

// Ask sends a user query through the session's conversation to the LLM
// backend and records both sides. On failure the history is unchanged.
func (s *Server) Ask(ctx context.Context, sess *Session, query string) (string, error) {
	return s.ask(ctx, sess, query, nil)
}

// ask runs one exchange. If emit is non-nil it receives the reply as it is
// produced (in one piece when the backend cannot stream).
func (s *Server) ask(ctx context.Context, sess *Session, query string, emit func(string)) (string, error) {
	backend := s.completer()
	if backend == nil {
		return "", ErrNoBackend
	}
	// One exchange at a time per session keeps the history well ordered.
	sess.askMu.Lock()
	defer sess.askMu.Unlock()

	// Asking about something draws the graph's attention to it, and what
	// the graph knows about it goes to the model with the question.
	var facts []string
	if s.config.EnableKnowledge {
		facts = s.graph.Attend(query, maxFacts)
	}
	msgs, model := sess.prompt(query, facts)
	var reply string
	var err error
	if streamer, ok := backend.(StreamCompleter); ok && emit != nil {
		reply, err = streamer.CompleteStream(ctx, model, msgs, emit)
	} else {
		reply, err = backend.Complete(ctx, model, msgs)
		if err == nil && emit != nil {
			emit(reply)
		}
	}
	if err != nil {
		return "", err
	}
	sess.AddMessage("user", query)
	sess.AddMessage("assistant", reply)
	s.changed()
	return reply, nil
}

// NewSession creates a new AI conversation session.
// It returns ErrTooManySessions once Config.MaxSessions (if non-zero) is
// reached.
func (s *Server) NewSession(user string) (*Session, error) {
	sess, err := s.newSession(user)
	if err == nil {
		s.changed()
	}
	return sess, err
}

func (s *Server) newSession(user string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if max := s.config.MaxSessions; max > 0 && len(s.sessions) >= max {
		return nil, ErrTooManySessions
	}
	id := s.nextID.Add(1)
	sess := &Session{
		ID:        id,
		User:      user,
		CreatedAt: time.Now(),
		Model:     s.models.Active(),
		Messages:  make([]Message, 0),
		Context:   make(map[string]string),
	}
	sess.node = sessionFSNode(s, sess)
	s.sessions[id] = sess
	return sess, nil
}

// GetSession retrieves a session by ID.
func (s *Server) GetSession(id uint64) (*Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[id]
	return sess, ok
}

// ListSessions returns all active sessions.
func (s *Server) ListSessions() []*Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		result = append(result, sess)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

// Session represents an AI conversation with state.
type Session struct {
	mu        sync.RWMutex
	askMu     sync.Mutex
	stream    *replyStream // the most recent streamed reply, if any
	node      *FSNode
	ID        uint64
	User      string
	Model     string
	CreatedAt time.Time
	Messages  []Message
	Context   map[string]string
}

// prompt builds the message list for the next exchange: the session context
// as a system message, the history so far, then the new query.
func (s *Session) prompt(query string, facts []string) ([]Message, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	msgs := make([]Message, 0, len(s.Messages)+3)
	if len(s.Context) > 0 {
		keys := make([]string, 0, len(s.Context))
		for k := range s.Context {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("Session context:\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s=%s\n", k, s.Context[k])
		}
		msgs = append(msgs, Message{Role: "system", Content: b.String()})
	}
	if len(facts) > 0 {
		msgs = append(msgs, Message{Role: "system", Content: "Facts from the knowledge graph, as (relation subject object <strength, confidence>):\n" +
			strings.Join(facts, "\n") + "\n"})
	}
	msgs = append(msgs, s.Messages...)
	msgs = append(msgs, Message{Role: "user", Content: query, Timestamp: time.Now()})
	return msgs, s.Model
}

// LastReply returns the most recent assistant message, if any.
func (s *Session) LastReply() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role == "assistant" {
			return s.Messages[i].Content
		}
	}
	return ""
}

// SetModel changes the model used for this session's next exchanges.
func (s *Session) SetModel(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Model = model
}

// Message is a single message in a conversation.
type Message struct {
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
}

// AddMessage appends a message to the session history.
func (s *Session) AddMessage(role, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Messages = append(s.Messages, Message{
		Role:      role,
		Content:   content,
		Timestamp: time.Now(),
	})
}

// History returns the conversation history as a formatted string.
func (s *Session) History() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var b strings.Builder
	for _, m := range s.Messages {
		fmt.Fprintf(&b, "[%s] %s: %s\n", m.Timestamp.Format(time.RFC3339), m.Role, m.Content)
	}
	return b.String()
}

// SetContext updates session context (pwd, shell, etc.)
func (s *Session) SetContext(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Context[key] = value
}

// Meta returns session metadata as a formatted string.
func (s *Session) Meta() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fmt.Sprintf("id: %d\nuser: %s\nmodel: %s\ncreated: %s\nmessages: %d\n",
		s.ID, s.User, s.Model, s.CreatedAt.Format(time.RFC3339), len(s.Messages))
}
