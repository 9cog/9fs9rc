package aifs

import (
	"io"
	"net"
	"strings"
	"testing"

	"github.com/rminnich/go9p"
)

// serve9P starts a real 9P server on a loopback port and returns its
// address.
func serve9P(t *testing.T, srv *Server) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	n := NewNineP(srv)
	if !n.Start(n) {
		t.Fatal("9P server failed to start")
	}
	go n.StartListener(l)
	return l.Addr().String()
}

func mount9P(t *testing.T, addr, user string) *go9p.Clnt {
	t.Helper()
	c, err := go9p.Mount("tcp", addr, "", 8192, namedUser(user))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Unmount)
	return c
}

func read9P(t *testing.T, c *go9p.Clnt, path string) string {
	t.Helper()
	f, err := c.FOpen(path, go9p.OREAD)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func write9P(t *testing.T, c *go9p.Clnt, path, data string) error {
	t.Helper()
	f, err := c.FOpen(path, go9p.OWRITE)
	if err != nil {
		return err
	}
	defer f.Close()
	for buf := []byte(data); len(buf) > 0; {
		n, err := f.Write(buf)
		if err != nil {
			return err
		}
		buf = buf[n:]
	}
	return nil
}

// TestNinePEndToEnd drives the whole path a shell takes: 9P client -> aifs
// -> OpenAI-compatible HTTP backend -> back out through a file read.
func TestNinePEndToEnd(t *testing.T) {
	ts := fakeOpenAI(t)
	t.Setenv("AIFS_TEST_KEY", "sekrit")
	cfg := DefaultConfig()
	cfg.Backend = BackendConfig{BaseURL: ts.URL + "/v1", APIKeyEnv: "AIFS_TEST_KEY"}
	addr := serve9P(t, NewServer(cfg))
	alice := mount9P(t, addr, "alice")

	id := strings.TrimSpace(read9P(t, alice, "sessions/clone"))
	if id == "" {
		t.Fatal("clone returned no session id")
	}
	dir := "sessions/" + id

	if err := write9P(t, alice, dir+"/ctl", "what is 9P?\n"); err != nil {
		t.Fatal(err)
	}
	want := "[claude:claude-sonnet-5-5] 1 messages; last: what is 9P?\n"
	if got := read9P(t, alice, dir+"/ctl"); got != want {
		t.Errorf("ctl = %q, want %q", got, want)
	}
	if hist := read9P(t, alice, dir+"/history"); !strings.Contains(hist, "user: what is 9P?") {
		t.Errorf("history = %q", hist)
	}

	// Directory listings: the session shows up, with its owner.
	f, err := alice.FOpen("sessions", go9p.OREAD)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := f.Readdir(0)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, e := range entries {
		names[e.Name] = e.Uid
	}
	if names["clone"] == "" || names[id] != "alice" {
		t.Errorf("sessions listing = %v", names)
	}

	// Another user can see the session exists but cannot get inside it.
	mallory := mount9P(t, addr, "mallory")
	if _, err := mallory.FOpen(dir+"/history", go9p.OREAD); err == nil {
		t.Error("mallory opened alice's history")
	}
	if err := write9P(t, mallory, dir+"/ctl", "hi"); err == nil {
		t.Error("mallory wrote to alice's ctl")
	}

	// Read-only files reject writes; unknown paths do not exist.
	if err := write9P(t, alice, "config", "x"); err == nil {
		t.Error("write to read-only config succeeded")
	}
	if _, err := alice.FOpen("sessions/999/ctl", go9p.OREAD); err == nil {
		t.Error("opened a session that does not exist")
	}
}

// TestNinePLargeDirAndFile reads content far bigger than one 9P message.
func TestNinePLargeDirAndFile(t *testing.T) {
	srv, _ := newTestServer(t)
	for i := 0; i < 300; i++ {
		if _, err := srv.NewSession("alice"); err != nil {
			t.Fatal(err)
		}
	}
	c := mount9P(t, serve9P(t, srv), "alice")

	f, err := c.FOpen("sessions", go9p.OREAD)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := f.Readdir(0)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 301 {
		t.Errorf("listed %d entries, want 301", len(entries))
	}

	verts := read9P(t, c, "topology/vertices")
	if got := strings.Count(verts, "\n"); got != 600 {
		t.Errorf("topology/vertices has %d lines, want 600", got)
	}
	if !strings.Contains(read9P(t, c, "topology/lifecycle"), "edges: 1200") {
		t.Error("lifecycle missing edge count")
	}
}

func TestNinePKnowledge(t *testing.T) {
	srv, _ := newTestServer(t)
	alice := mount9P(t, serve9P(t, srv), "alice")
	if err := write9P(t, alice, "knowledge/ctl", "node ConceptNode Cat\nnode ConceptNode Animal\n"); err != nil {
		t.Fatal(err)
	}
	if err := write9P(t, alice, "knowledge/ctl", "link InheritanceLink 1 2"); err != nil {
		t.Fatal(err)
	}
	if got := read9P(t, alice, "knowledge/concepts"); !strings.Contains(got, "1\tCat") || !strings.Contains(got, "2\tAnimal") {
		t.Errorf("concepts = %q", got)
	}
	if err := write9P(t, alice, "knowledge/ctl", "link InheritanceLink 1 99"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("bad link err = %v", err)
	}
	// Write then read with separate opens, as a shell does.
	if err := write9P(t, alice, "knowledge/query", "InheritanceLink 2 1"); err != nil {
		t.Fatal(err)
	}
	if got := read9P(t, alice, "knowledge/query"); !strings.Contains(got, "InheritanceLink [1 2]") {
		t.Errorf("query = %q", got)
	}
	if got := read9P(t, mount9P(t, serve9P(t, srv), "bob"), "knowledge/query"); got != "" {
		t.Errorf("bob sees alice's query: %q", got)
	}
}

func TestNinePBackendErrorReachesClient(t *testing.T) {
	srv, _ := newTestServer(t)
	srv.SetBackend(nil)
	c := mount9P(t, serve9P(t, srv), "alice")
	id := strings.TrimSpace(read9P(t, c, "sessions/clone"))
	err := write9P(t, c, "sessions/"+id+"/ctl", "hello")
	if err == nil || !strings.Contains(err.Error(), "no LLM backend") {
		t.Errorf("err = %v, want the backend error", err)
	}
}
