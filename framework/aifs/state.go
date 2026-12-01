package aifs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"
)

// stateVersion is bumped when the snapshot format changes incompatibly.
const stateVersion = 1

// snapshot is everything a restart must not lose: conversations, the
// knowledge graph, the model choice and the lifecycle phase. The 120-cell
// itself is regenerated, not stored.
type snapshot struct {
	Version     int            `json:"version"`
	SavedAt     time.Time      `json:"saved_at"`
	NextSession uint64         `json:"next_session"`
	ActiveModel string         `json:"active_model"`
	Phase       string         `json:"phase"`
	Sessions    []sessionState `json:"sessions"`
	NextAtom    uint64         `json:"next_atom"`
	Atoms       []*Atom        `json:"atoms"`
	RAG         []ragChunk     `json:"rag,omitempty"`
	Topology    *overlay       `json:"topology,omitempty"`
}

type sessionState struct {
	ID        uint64            `json:"id"`
	User      string            `json:"user"`
	Model     string            `json:"model"`
	CreatedAt time.Time         `json:"created"`
	Messages  []Message         `json:"messages"`
	Context   map[string]string `json:"context,omitempty"`
}

func (s *Server) snapshot() *snapshot {
	snap := &snapshot{
		Version:     stateVersion,
		SavedAt:     time.Now().UTC(),
		ActiveModel: s.models.Active(),
		Phase:       s.topology.Phase().String(),
	}
	for _, sess := range s.ListSessions() {
		sess.mu.RLock()
		st := sessionState{
			ID: sess.ID, User: sess.User, Model: sess.Model, CreatedAt: sess.CreatedAt,
			Messages: append([]Message(nil), sess.Messages...),
			Context:  make(map[string]string, len(sess.Context)),
		}
		for k, v := range sess.Context {
			st.Context[k] = v
		}
		sess.mu.RUnlock()
		snap.Sessions = append(snap.Sessions, st)
	}
	snap.NextSession = s.nextID.Load()
	snap.Atoms, snap.NextAtom = s.graph.export()
	snap.Topology = s.topology.exportOverlay()
	s.rag.mu.RLock()
	snap.RAG = append([]ragChunk(nil), s.rag.chunks...)
	s.rag.mu.RUnlock()
	return snap
}

// SaveState writes the server state to Config.StateFile. The file is
// replaced atomically, so a crash mid-write leaves the previous state.
func (s *Server) SaveState() error {
	path := s.config.StateFile
	if path == "" {
		return nil
	}
	// One writer at a time, and the snapshot is taken inside the lock so
	// that a later save can never be overwritten by an earlier one.
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	data, err := json.MarshalIndent(s.snapshot(), "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// Conversations are private: keep the file owner-only.
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// LoadState restores the server from Config.StateFile. A missing file is
// not an error (first run); an unreadable or malformed one is, so that it
// is never silently overwritten by an empty state.
func (s *Server) LoadState() error {
	path := s.config.StateFile
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if snap.Version != stateVersion {
		return fmt.Errorf("%s: state version %d, this server reads version %d", path, snap.Version, stateVersion)
	}
	if err := s.graph.restore(snap.Atoms, snap.NextAtom); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	if err := s.topology.restoreOverlay(snap.Topology); err != nil {
		return fmt.Errorf("%s: topology: %w", path, err)
	}
	s.rag.mu.Lock()
	s.rag.chunks = snap.RAG
	s.rag.mu.Unlock()

	s.mu.Lock()
	s.sessions = make(map[uint64]*Session, len(snap.Sessions))
	next := snap.NextSession
	for _, st := range snap.Sessions {
		sess := &Session{
			ID: st.ID, User: st.User, Model: st.Model, CreatedAt: st.CreatedAt,
			Messages: st.Messages, Context: st.Context,
		}
		if sess.Messages == nil {
			sess.Messages = make([]Message, 0)
		}
		if sess.Context == nil {
			sess.Context = make(map[string]string)
		}
		sess.node = sessionFSNode(s, sess)
		s.sessions[sess.ID] = sess
		if sess.ID > next {
			next = sess.ID
		}
	}
	s.nextID.Store(next)
	s.mu.Unlock()

	// The saved model may no longer be offered; keep the current one then.
	if snap.ActiveModel != "" {
		_ = s.models.SetActive(snap.ActiveModel)
	}
	for p, name := range phaseNames {
		if name == snap.Phase {
			s.topology.SetPhase(p)
		}
	}
	return nil
}

// changed is called after every state mutation. Saving is synchronous: the
// state is small, and a write that has returned to the client is on disk.
func (s *Server) changed() {
	if err := s.SaveState(); err != nil {
		log.Printf("aifs: saving state: %v", err)
	}
}
