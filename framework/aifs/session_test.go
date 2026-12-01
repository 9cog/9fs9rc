package aifs

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// echoBackend replies with the model and the last user message, and records
// what it was sent.
type echoBackend struct {
	mu   sync.Mutex
	seen [][]Message
	err  error
}

func (e *echoBackend) Complete(_ context.Context, model string, msgs []Message) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return "", e.err
	}
	e.seen = append(e.seen, msgs)
	return fmt.Sprintf("%s says: %s", model, msgs[len(msgs)-1].Content), nil
}

func newTestServer(t *testing.T) (*Server, *echoBackend) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Backend.BaseURL = ""
	srv := NewServer(cfg)
	backend := &echoBackend{}
	srv.SetBackend(backend)
	return srv, backend
}

// cloneSession opens sessions/clone as user and returns the session dir.
func cloneSession(t *testing.T, tree *FSNode, user string) (id string, dir *FSNode) {
	t.Helper()
	clone, err := tree.Lookup(user, "sessions/clone")
	if err != nil {
		t.Fatal(err)
	}
	h, err := clone.Open(user)
	if err != nil {
		t.Fatal(err)
	}
	id = strings.TrimSpace(h.ReadFn())
	dir, err = tree.Lookup(user, "sessions/"+id)
	if err != nil {
		t.Fatal(err)
	}
	return id, dir
}

func TestSessionRoundTrip(t *testing.T) {
	srv, backend := newTestServer(t)
	tree := FSTree(srv)
	_, dir := cloneSession(t, tree, "alice")

	if err := dir.Children["context"].WriteFn("pwd=/home/alice"); err != nil {
		t.Fatal(err)
	}
	if err := dir.Children["ctl"].WriteFn("what is 9P?\n"); err != nil {
		t.Fatal(err)
	}
	if got := dir.Children["ctl"].ReadFn(); !strings.Contains(got, "says: what is 9P?") {
		t.Errorf("ctl = %q", got)
	}
	if err := dir.Children["ctl"].WriteFn("and Styx?"); err != nil {
		t.Fatal(err)
	}
	hist := dir.Children["history"].ReadFn()
	for _, want := range []string{"user: what is 9P?", "assistant: ", "user: and Styx?"} {
		if !strings.Contains(hist, want) {
			t.Errorf("history missing %q:\n%s", want, hist)
		}
	}
	// The second request carries the context and the whole conversation.
	second := backend.seen[1]
	if second[0].Role != "system" || !strings.Contains(second[0].Content, "pwd=/home/alice") {
		t.Errorf("missing context system message: %+v", second[0])
	}
	if len(second) != 4 {
		t.Errorf("second request has %d messages, want 4", len(second))
	}
	if !strings.Contains(dir.Children["meta"].ReadFn(), "user: alice") {
		t.Error("meta missing user")
	}
}

func TestSessionAskFailureLeavesHistoryUntouched(t *testing.T) {
	srv, backend := newTestServer(t)
	_, dir := cloneSession(t, FSTree(srv), "alice")
	backend.err = fmt.Errorf("backend down")
	if err := dir.Children["ctl"].WriteFn("hello"); err == nil {
		t.Fatal("want error from failing backend")
	}
	if hist := dir.Children["history"].ReadFn(); hist != "" {
		t.Errorf("history should be empty, got %q", hist)
	}

	srv.SetBackend(nil)
	if err := dir.Children["ctl"].WriteFn("hello"); err != ErrNoBackend {
		t.Errorf("err = %v, want ErrNoBackend", err)
	}
}

func TestSessionModel(t *testing.T) {
	srv, _ := newTestServer(t)
	tree := FSTree(srv)
	_, dir := cloneSession(t, tree, "alice")
	if err := dir.Children["model"].WriteFn("no-such-model"); err == nil {
		t.Error("unknown model accepted")
	}
	if err := dir.Children["model"].WriteFn("claude:claude-opus-5-5\n"); err != nil {
		t.Fatal(err)
	}
	if err := dir.Children["ctl"].WriteFn("hi"); err != nil {
		t.Fatal(err)
	}
	if got := dir.Children["ctl"].ReadFn(); !strings.HasPrefix(got, "claude:claude-opus-5-5 says") {
		t.Errorf("ctl = %q", got)
	}
	// models/active only affects sessions created afterwards.
	if err := tree.Children["models"].Children["active"].WriteFn("claude:claude-haiku-4-5-20251001"); err != nil {
		t.Fatal(err)
	}
	_, dir2 := cloneSession(t, tree, "alice")
	if got := dir2.Children["model"].ReadFn(); !strings.Contains(got, "haiku") {
		t.Errorf("new session model = %q", got)
	}
}

func TestCloneConcurrent(t *testing.T) {
	srv, _ := newTestServer(t)
	tree := FSTree(srv)
	clone := tree.Children["sessions"].Children["clone"]
	const n = 50
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h, err := clone.Open(fmt.Sprintf("user%d", i))
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = strings.TrimSpace(h.ReadFn())
		}(i)
	}
	wg.Wait()
	// Each opener must get its own session, owned by itself.
	seen := make(map[string]bool)
	for i, id := range ids {
		if seen[id] {
			t.Fatalf("session %s handed out twice", id)
		}
		seen[id] = true
		dir, err := tree.Lookup(fmt.Sprintf("user%d", i), "sessions/"+id)
		if err != nil {
			t.Fatal(err)
		}
		if dir.Owner != fmt.Sprintf("user%d", i) {
			t.Errorf("session %s owned by %q, want user%d", id, dir.Owner, i)
		}
	}
	if got := len(tree.Children["sessions"].List()); got != n+1 {
		t.Errorf("sessions lists %d entries, want %d", got, n+1)
	}
}

func TestSessionIsolation(t *testing.T) {
	srv, _ := newTestServer(t)
	tree := FSTree(srv)
	id, _ := cloneSession(t, tree, "alice")
	if _, err := tree.Lookup("mallory", "sessions/"+id+"/history"); err != ErrPermission {
		t.Errorf("mallory lookup err = %v, want ErrPermission", err)
	}
	if _, err := tree.Lookup("alice", "sessions/"+id+"/history"); err != nil {
		t.Errorf("alice lookup: %v", err)
	}
	if _, err := tree.Lookup("alice", "sessions/999"); err == nil {
		t.Error("lookup of missing session succeeded")
	}
}

func TestMaxSessions(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxSessions = 2
	srv := NewServer(cfg)
	for i := 0; i < 2; i++ {
		if _, err := srv.NewSession("u"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.NewSession("u"); err != ErrTooManySessions {
		t.Errorf("err = %v, want ErrTooManySessions", err)
	}
}

func TestKnowledgeQueryPerUser(t *testing.T) {
	srv, _ := newTestServer(t)
	tree := FSTree(srv)
	cat := srv.graph.AddNode(ConceptNode, "Cat", TruthValue{1.0, 0.9})
	animal := srv.graph.AddNode(ConceptNode, "Animal", TruthValue{1.0, 0.9})
	srv.graph.AddLink(InheritanceLink, []uint64{cat.ID, animal.ID}, TruthValue{1.0, 0.95})
	query := tree.Children["knowledge"].Children["query"]
	a, _ := query.Open("alice")
	b, _ := query.Open("bob")
	if err := a.WriteFn(fmt.Sprintf("InheritanceLink %d 1", animal.ID)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.ReadFn(), "InheritanceLink") {
		t.Error("alice's query has no result")
	}
	if b.ReadFn() != "" {
		t.Error("bob sees alice's query result")
	}
	// A later open by the same user still sees the result.
	if a2, _ := query.Open("alice"); !strings.Contains(a2.ReadFn(), "InheritanceLink") {
		t.Error("alice's result lost between opens")
	}
}

// fakeOpenAI is a minimal OpenAI-compatible server, standing in for
// `aichat --serve`.
func fakeOpenAI(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"claude:claude-sonnet-5-5","type":"chat"},{"id":"openai:gpt-test"},`+
			`{"id":"fake:embedder","type":"embedding"},{"id":"fake:ranker","type":"reranker"}]}`)
	})
	// Embeddings are bags of words hashed into 64 buckets, so texts that
	// share words are similar.
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string
			Input []string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fake:embedder" {
			http.Error(w, "bad embeddings request for model "+req.Model, http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var data []item
		for i, text := range req.Input {
			vec := make([]float32, 64)
			for word := range words(text) {
				h := fnv.New32a()
				h.Write([]byte(word))
				vec[h.Sum32()%64]++
			}
			data = append(data, item{i, vec})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sekrit" {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		var req struct {
			Model    string
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply := fmt.Sprintf("[%s] %d messages; last: %s", req.Model, len(req.Messages), req.Messages[len(req.Messages)-1].Content)
		if req.Messages[0].Role == "system" {
			reply += " | system: " + req.Messages[0].Content
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": reply}}},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func TestHTTPBackend(t *testing.T) {
	ts := fakeOpenAI(t)
	t.Setenv("AIFS_TEST_KEY", "sekrit")
	cfg := DefaultConfig()
	cfg.Backend = BackendConfig{BaseURL: ts.URL + "/v1", APIKeyEnv: "AIFS_TEST_KEY"}
	srv := NewServer(cfg)

	if err := srv.SyncModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	list := srv.models.List()
	if strings.Contains(list, "embedder") || strings.Contains(list, "ranker") {
		t.Errorf("non-chat models offered to sessions:\n%s", list)
	}
	if srv.embedModel() != "fake:embedder" {
		t.Errorf("embed model = %q", srv.embedModel())
	}
	if !strings.Contains(list, "openai:gpt-test") || strings.Contains(list, "opus") {
		t.Errorf("registry not replaced by backend models:\n%s", list)
	}
	if srv.models.Active() != "claude:claude-sonnet-5-5" {
		t.Errorf("active = %q", srv.models.Active())
	}

	sess, _ := srv.NewSession("alice")
	reply, err := srv.Ask(context.Background(), sess, "ping")
	if err != nil {
		t.Fatal(err)
	}
	if reply != "[claude:claude-sonnet-5-5] 1 messages; last: ping" {
		t.Errorf("reply = %q", reply)
	}

	// A wrong key surfaces the backend's error instead of a made-up reply.
	srv.SetBackend(NewHTTPBackend(ts.URL+"/v1", "wrong"))
	if _, err := srv.Ask(context.Background(), sess, "ping"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v, want 401", err)
	}
}
