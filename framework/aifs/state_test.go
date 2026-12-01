package aifs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newStatefulServer(t *testing.T, path string) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Backend.BaseURL = ""
	cfg.StateFile = path
	srv := NewServer(cfg)
	srv.SetBackend(&echoBackend{})
	return srv
}

func TestStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	srv := newStatefulServer(t, path)
	if err := srv.LoadState(); err != nil {
		t.Fatalf("first run with no state file: %v", err)
	}
	tree := FSTree(srv)

	// Change every kind of state, all through the filesystem.
	id, dir := cloneSession(t, tree, "alice")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(dir.Children["context"].WriteFn("pwd=/home/alice"))
	must(dir.Children["model"].WriteFn("claude:claude-opus-5-5"))
	must(dir.Children["ctl"].WriteFn("remember this"))
	must(tree.Children["models"].Children["active"].WriteFn("claude:claude-haiku-4-5-20251001"))
	must(tree.Children["topology"].Children["lifecycle"].WriteFn("maturity"))
	kctl := tree.Children["knowledge"].Children["ctl"]
	must(kctl.WriteFn("node ConceptNode Cat 1.0 0.9\nnode ConceptNode Animal\n"))
	must(kctl.WriteFn("link InheritanceLink 1 2 tv 0.95 0.8"))

	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0600 {
		t.Errorf("state file mode = %v, want 0600", info.Mode().Perm())
	}

	// "Restart": a brand-new server reading the same file.
	srv2 := newStatefulServer(t, path)
	must(srv2.LoadState())
	tree2 := FSTree(srv2)

	dir2, err := tree2.Lookup("alice", "sessions/"+id)
	if err != nil {
		t.Fatalf("session not restored: %v", err)
	}
	if _, err := tree2.Lookup("mallory", "sessions/"+id+"/history"); err != ErrPermission {
		t.Errorf("restored session lost its owner: err = %v", err)
	}
	hist := dir2.Children["history"].ReadFn()
	if !strings.Contains(hist, "user: remember this") || !strings.Contains(hist, "assistant: ") {
		t.Errorf("history not restored:\n%s", hist)
	}
	if got := dir2.Children["context"].ReadFn(); got != "pwd=/home/alice\n" {
		t.Errorf("context = %q", got)
	}
	if got := dir2.Children["model"].ReadFn(); got != "claude:claude-opus-5-5\n" {
		t.Errorf("session model = %q", got)
	}
	if got := srv2.models.Active(); !strings.Contains(got, "haiku") {
		t.Errorf("active model = %q", got)
	}
	if got := srv2.topology.Phase(); got != PhaseMaturity {
		t.Errorf("phase = %v", got)
	}
	stats := srv2.graph.Stats()
	if !strings.Contains(stats, "total_atoms: 3") || !strings.Contains(stats, "links: 1") {
		t.Errorf("graph not restored:\n%s", stats)
	}
	// Indexes are rebuilt, not just the atoms.
	if got := srv2.graph.Query(InheritanceLink, 2, 1); len(got) != 1 || got[0].TV.Strength != 0.95 {
		t.Errorf("query after restore = %v", got)
	}
	if got := srv2.graph.AddNode(ConceptNode, "Cat", TruthValue{1, 0.5}); got.ID != 1 {
		t.Errorf("restored node not found by name: got id %d", got.ID)
	}

	// New IDs continue after the restored ones instead of colliding.
	id2, _ := cloneSession(t, tree2, "bob")
	if id2 == id {
		t.Errorf("new session reused id %s", id)
	}
	if a := srv2.graph.AddNode(ConceptNode, "Dog", TruthValue{1, 0.9}); a.ID != 4 {
		t.Errorf("new atom id = %d, want 4", a.ID)
	}
}

func TestLoadStateRejectsBadFiles(t *testing.T) {
	for name, content := range map[string]string{
		"garbage":      "not json",
		"version":      `{"version": 99}`,
		"dangling":     `{"version":1,"atoms":[{"id":1,"type":"InheritanceLink","outgoing":[7]}]}`,
		"unknown type": `{"version":1,"atoms":[{"id":1,"type":"NoSuchType","name":"x"}]}`,
	} {
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		srv := newStatefulServer(t, path)
		if err := srv.LoadState(); err == nil {
			t.Errorf("%s: LoadState accepted a bad state file", name)
		}
		// The bad file must still be there, untouched.
		if got, _ := os.ReadFile(path); string(got) != content {
			t.Errorf("%s: state file was modified", name)
		}
	}
}

func TestKnowledgeExec(t *testing.T) {
	g := NewKnowledgeGraph()
	for _, bad := range []string{
		"", "node", "node NoSuchType x", "node InheritanceLink x", "link ConceptNode 1",
		"node ConceptNode x 2 0.5", "node ConceptNode x 0.5", "link InheritanceLink 1 2",
		"link InheritanceLink tv 1 1", "frob ConceptNode x",
	} {
		if _, err := g.Exec(bad); err == nil {
			t.Errorf("Exec(%q) succeeded", bad)
		}
	}
	if len(g.atoms) != 0 {
		t.Fatalf("failed commands left %d atoms", len(g.atoms))
	}
	a, err := g.Exec("node ConceptNode Cat")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := g.Exec("node ConceptNode Animal 0.9 0.5")
	l1, err := g.Exec("link InheritanceLink 1 2 tv 0.9 0.5")
	if err != nil {
		t.Fatal(err)
	}
	// Asserting the same link again revises it rather than duplicating it.
	l2, _ := g.Exec("link InheritanceLink 1 2 tv 0.9 0.5")
	if l1.ID != l2.ID || l2.TV.Confidence <= 0.5 {
		t.Errorf("repeat link: ids %d/%d, tv %v", l1.ID, l2.ID, l2.TV)
	}
	if l3, _ := g.Exec("link InheritanceLink 2 1"); l3.ID == l1.ID {
		t.Error("link with reversed targets treated as the same link")
	}
	if a.ID != 1 || b.TV.Strength != 0.9 || len(g.atoms) != 4 {
		t.Errorf("graph = %v", g.Stats())
	}
}
