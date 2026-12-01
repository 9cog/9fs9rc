package aifs

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rminnich/go9p"
)

// sseBackend is an OpenAI-compatible streaming server. It sends the first
// chunk, then waits for release before sending the rest, so a test can
// observe the reply while it is still being produced. If truncate is set
// the connection ends without a finish marker.
type sseBackend struct {
	*httptest.Server
	release  chan struct{}
	truncate bool
}

func newSSEBackend(t *testing.T) *sseBackend {
	t.Helper()
	b := &sseBackend{release: make(chan struct{})}
	frame := func(w http.ResponseWriter, content string, finish any) {
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{
			"index": 0, "delta": map[string]string{"content": content}, "finish_reason": finish,
		}}})
		fmt.Fprintf(w, "data: %s\n\n", data)
		w.(http.Flusher).Flush()
	}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Stream bool }
		json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			http.Error(w, "expected a streaming request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		frame(w, "", nil) // role-only opening frame, as aichat sends
		frame(w, "Hello, ", nil)
		select {
		case <-b.release:
		case <-r.Context().Done():
			return
		}
		frame(w, "world", nil)
		if b.truncate {
			return
		}
		frame(w, "", "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(b.Close)
	return b
}

func streamServer(t *testing.T, b *sseBackend) (*go9p.Clnt, string) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Backend = BackendConfig{BaseURL: b.URL}
	c := mount9P(t, serve9P(t, NewServer(cfg)), "alice")
	id := strings.TrimSpace(read9P(t, c, "sessions/clone"))
	return c, "sessions/" + id
}

func TestStreamDeliversReplyAsItArrives(t *testing.T) {
	b := newSSEBackend(t)
	c, dir := streamServer(t, b)

	// The write must return while the backend is still mid-reply.
	wrote := make(chan error, 1)
	go func() { wrote <- write9P(t, c, dir+"/stream", "greet me") }()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("write to stream blocked until the reply finished")
	}

	f, err := c.FOpen(dir+"/stream", go9p.OREAD)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, err := f.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); got != "Hello, " {
		t.Fatalf("first read = %q, want the first chunk only", got)
	}
	// Nothing is recorded until the reply is complete.
	if hist := read9P(t, c, dir+"/history"); hist != "" {
		t.Errorf("history written before the reply finished: %q", hist)
	}

	close(b.release)
	var rest strings.Builder
	for {
		n, err := f.Read(buf)
		if n == 0 || err != nil {
			break
		}
		rest.Write(buf[:n])
	}
	if rest.String() != "world\n" {
		t.Errorf("rest of stream = %q", rest.String())
	}
	if hist := read9P(t, c, dir+"/history"); !strings.Contains(hist, "user: greet me") || !strings.Contains(hist, "assistant: Hello, world") {
		t.Errorf("history = %q", hist)
	}
	// A reader arriving after the end gets the whole reply, and ctl agrees.
	if got := read9P(t, c, dir+"/stream"); got != "Hello, world\n" {
		t.Errorf("late read = %q", got)
	}
	if got := read9P(t, c, dir+"/ctl"); got != "Hello, world\n" {
		t.Errorf("ctl = %q", got)
	}
}

func TestStreamCutShortIsAnError(t *testing.T) {
	b := newSSEBackend(t)
	b.truncate = true
	close(b.release)
	c, dir := streamServer(t, b)
	if err := write9P(t, c, dir+"/stream", "greet me"); err != nil {
		t.Fatal(err)
	}
	f, err := c.FOpen(dir+"/stream", go9p.OREAD)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4096)
	var got strings.Builder
	var readErr error
	for {
		n, err := f.Read(buf)
		got.Write(buf[:n])
		if err != nil {
			readErr = err
			break
		}
		if n == 0 {
			break
		}
	}
	if readErr == nil || !strings.Contains(readErr.Error(), "before the reply was complete") {
		t.Errorf("read of a truncated reply: got %q, err = %v; want an error", got.String(), readErr)
	}
	if hist := read9P(t, c, dir+"/history"); hist != "" {
		t.Errorf("truncated reply was recorded: %q", hist)
	}
}

// A backend that cannot stream still works through the stream file.
func TestStreamWithNonStreamingBackend(t *testing.T) {
	srv, _ := newTestServer(t)
	c := mount9P(t, serve9P(t, srv), "alice")
	dir := "sessions/" + strings.TrimSpace(read9P(t, c, "sessions/clone"))
	if got := read9P(t, c, dir+"/stream"); got != "" {
		t.Errorf("stream before any query = %q", got)
	}
	if err := write9P(t, c, dir+"/stream", "ping"); err != nil {
		t.Fatal(err)
	}
	if got := read9P(t, c, dir+"/stream"); got != "claude:claude-sonnet-5-5 says: ping\n" {
		t.Errorf("stream = %q", got)
	}
	srv.SetBackend(nil)
	if err := write9P(t, c, dir+"/stream", "ping"); err == nil {
		t.Error("write with no backend succeeded")
	}
}
