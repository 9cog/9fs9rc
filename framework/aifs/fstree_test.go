package aifs

import (
	"fmt"
	"strings"
	"testing"
)

func TestFSTree(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	if tree.Name != "ai" {
		t.Errorf("root = %q", tree.Name)
	}
	for _, name := range []string{"features", "sessions", "models", "knowledge", "topology", "config"} {
		if _, ok := tree.Children[name]; !ok {
			t.Errorf("missing: %s", name)
		}
	}
}

func TestFSTreeFeatures(t *testing.T) {
	tree := FSTree(NewServer(nil))
	for _, name := range []string{"chat", "complete", "embed", "rag"} {
		node, ok := tree.Children["features"].Children[name]
		if !ok {
			t.Errorf("missing feature: %s", name)
			continue
		}
		if !strings.Contains(node.ReadFn(), "name: "+name) {
			t.Errorf("%s missing name", name)
		}
	}
}

func TestFSTreeModels(t *testing.T) {
	tree := FSTree(NewServer(nil))
	models := tree.Children["models"]
	if !strings.Contains(models.Children["list"].ReadFn(), "claude") {
		t.Error("list missing claude")
	}
	if !strings.Contains(models.Children["active"].ReadFn(), "claude") {
		t.Error("active wrong")
	}
	if err := models.Children["active"].WriteFn("claude:claude-opus-5-5"); err != nil {
		t.Error(err)
	}
	if !strings.Contains(models.Children["active"].ReadFn(), "opus") {
		t.Error("not updated")
	}
}

func TestFSTreeKnowledge(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	kg := tree.Children["knowledge"]
	cat := srv.graph.AddNode(ConceptNode, "Cat", TruthValue{1.0, 0.9})
	animal := srv.graph.AddNode(ConceptNode, "Animal", TruthValue{1.0, 0.9})
	srv.graph.AddLink(InheritanceLink, []uint64{cat.ID, animal.ID}, TruthValue{1.0, 0.95})
	if !strings.Contains(kg.Children["stats"].ReadFn(), "total_atoms: 3") {
		t.Error("stats wrong")
	}
	if !strings.Contains(kg.Children["concepts"].ReadFn(), "Cat") {
		t.Error("concepts missing")
	}
	if !strings.Contains(kg.Children["relations"].ReadFn(), "InheritanceLink") {
		t.Error("relations missing")
	}
}

func TestFSTreeTopology(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	top := tree.Children["topology"]
	srv.topology.AddVertex("node-a", [4]float64{1, 0, 0, 0})
	srv.topology.AddVertex("node-b", [4]float64{0, 1, 0, 0})
	srv.topology.AddEdge(0, 1, 1.0)
	if !strings.Contains(top.Children["vertices"].ReadFn(), "node-a") {
		t.Error("missing vertex")
	}
	if err := top.Children["lifecycle"].WriteFn("growth"); err != nil {
		t.Error(err)
	}
	if !strings.Contains(top.Children["lifecycle"].ReadFn(), "growth") {
		t.Error("phase not set")
	}
}

func TestFSNodeStat(t *testing.T) {
	node := file("test", func() string { return "hello" })
	stat := node.Stat()
	if !strings.Contains(stat, "test") {
		t.Error("missing name")
	}
	if !strings.Contains(stat, "5") {
		t.Error("missing size")
	}
}

func TestFSNodeStatDir(t *testing.T) {
	d := dir("mydir")
	stat := d.Stat()
	if !strings.Contains(stat, "mydir") {
		t.Error("missing name")
	}
	if stat[0] != 'd' {
		t.Errorf("dir stat should start with 'd', got %q", string(stat[0]))
	}
}

func TestFSTreeConfigReadOnly(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	cfg := tree.Children["config"]
	content := cfg.ReadFn()
	if !strings.Contains(content, ":5641") {
		t.Error("config missing listen addr")
	}
	if !strings.Contains(content, "backend: http://127.0.0.1:8000/v1") {
		t.Errorf("config missing backend: %q", content)
	}
	// The model for new sessions is changed through models/active.
	if cfg.WriteFn != nil || cfg.Mode&0222 != 0 {
		t.Error("config should be read-only")
	}
}
func TestFSTreeSessionsAnonymous(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	// Opening clone with no user name creates an anonymous session.
	h, err := tree.Children["sessions"].Children["clone"].Open("")
	if err != nil {
		t.Fatal(err)
	}
	sessions := srv.ListSessions()
	if len(sessions) != 1 {
		t.Fatalf("got %d sessions", len(sessions))
	}
	if sessions[0].User != "anonymous" {
		t.Errorf("user = %q, want anonymous", sessions[0].User)
	}
	// Reading the opened clone returns the new session's ID.
	if got := h.ReadFn(); got != fmt.Sprintf("%d\n", sessions[0].ID) {
		t.Errorf("clone = %q", got)
	}
}
func TestFSTreeSessionsListReadFn(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	srv.NewSession("user1")
	srv.NewSession("user2")
	// The listing is clone plus one directory per session.
	var names []string
	for _, n := range tree.Children["sessions"].List() {
		names = append(names, n.Name)
	}
	if strings.Join(names, " ") != "clone 1 2" {
		t.Errorf("sessions list = %v", names)
	}
}
func TestFSTreeKnowledgeQuery(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	kg := tree.Children["knowledge"]
	cat := srv.graph.AddNode(ConceptNode, "Cat", TruthValue{1.0, 0.9})
	animal := srv.graph.AddNode(ConceptNode, "Animal", TruthValue{1.0, 0.9})
	srv.graph.AddLink(InheritanceLink, []uint64{cat.ID, animal.ID}, TruthValue{1.0, 0.95})

	query, err := kg.Children["query"].Open("alice")
	if err != nil {
		t.Fatal(err)
	}
	// Successful query with explicit slot
	if err := query.WriteFn(fmt.Sprintf("InheritanceLink %d 1", animal.ID)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.ReadFn(), "InheritanceLink") {
		t.Error("query result missing")
	}

	// Successful query without slot (slot = -1), with an existing target
	if err := query.WriteFn(fmt.Sprintf("InheritanceLink %d", cat.ID)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.ReadFn(), "InheritanceLink") {
		t.Error("slot -1 query result missing")
	}

	// MemberLink and EvaluationLink paths (no matching atoms, result is empty but no error)
	if err := query.WriteFn(fmt.Sprintf("MemberLink %d", cat.ID)); err != nil {
		t.Fatal(err)
	}
	if err := query.WriteFn(fmt.Sprintf("EvaluationLink %d", cat.ID)); err != nil {
		t.Fatal(err)
	}
	if err := query.WriteFn(fmt.Sprintf("SimilarityLink %d", cat.ID)); err != nil {
		t.Fatal(err)
	}
}

func TestFSTreeKnowledgeQueryErrors(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	query, err := tree.Children["knowledge"].Children["query"].Open("alice")
	if err != nil {
		t.Fatal(err)
	}

	// Too few parts
	if err := query.WriteFn("InheritanceLink"); err == nil {
		t.Error("expected error for too few parts")
	}
	// Invalid target ID
	if err := query.WriteFn("InheritanceLink notanumber"); err == nil {
		t.Error("expected error for bad ID")
	}
	// Invalid slot
	if err := query.WriteFn("InheritanceLink 1 notanumber"); err == nil {
		t.Error("expected error for bad slot")
	}
	// Unknown link type
	if err := query.WriteFn("FooLink 1"); err == nil {
		t.Error("expected error for unknown link type")
	}
}

func TestFSTreeLifecycleUnknownPhase(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	lifecycle := tree.Children["topology"].Children["lifecycle"]
	if err := lifecycle.WriteFn("nonexistent-phase"); err == nil {
		t.Error("expected error for unknown lifecycle phase")
	}
}

func TestFSTreeDisabledFeatures(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableKnowledge = false
	cfg.EnableTopology = false
	srv := NewServer(cfg)
	tree := FSTree(srv)
	if _, ok := tree.Children["knowledge"]; ok {
		t.Error("knowledge should be absent")
	}
	if _, ok := tree.Children["topology"]; ok {
		t.Error("topology should be absent")
	}
}

func TestFSTreeKnowledgeRelationsAllTypes(t *testing.T) {
	srv := NewServer(nil)
	tree := FSTree(srv)
	kg := tree.Children["knowledge"]
	a := srv.graph.AddNode(ConceptNode, "A", TruthValue{1.0, 0.9})
	b := srv.graph.AddNode(ConceptNode, "B", TruthValue{1.0, 0.9})
	srv.graph.AddLink(InheritanceLink, []uint64{a.ID, b.ID}, TruthValue{1.0, 0.9})
	srv.graph.AddLink(SimilarityLink, []uint64{a.ID, b.ID}, TruthValue{0.8, 0.7})
	srv.graph.AddLink(EvaluationLink, []uint64{a.ID, b.ID}, TruthValue{0.7, 0.6})
	rel := kg.Children["relations"].ReadFn()
	if !strings.Contains(rel, "InheritanceLink") {
		t.Error("missing InheritanceLink")
	}
	if !strings.Contains(rel, "SimilarityLink") {
		t.Error("missing SimilarityLink")
	}
	if !strings.Contains(rel, "EvaluationLink") {
		t.Error("missing EvaluationLink")
	}
}

func TestFSNodeStatNoReadPermission(t *testing.T) {
	// A node with mode 0 (no permissions) exercises the "no read" branch in Stat.
	n := &FSNode{Name: "secret", Mode: 0}
	stat := n.Stat()
	if !strings.Contains(stat, "secret") {
		t.Error("missing name in stat")
	}
	if stat[1] != '-' {
		t.Errorf("expected no-read '-', got %q", string(stat[1]))
	}
}

func TestFSNodeStatRWFile(t *testing.T) {
	// An rwfile (ModeRW = 0666) exercises the write-permission branch in Stat.
	n := rwfile("rw", func() string { return "data" }, func(string) error { return nil })
	stat := n.Stat()
	if !strings.Contains(stat, "rw") {
		t.Error("missing name")
	}
	if stat[2] != 'w' {
		t.Errorf("expected write 'w', got %q", string(stat[2]))
	}
}

func TestSessionFSNodeContextInvalidLine(t *testing.T) {
	srv := NewServer(nil)
	sess, _ := srv.NewSession("user")
	node := sess.node
	// A line without '=' should be silently skipped
	if err := node.Children["context"].WriteFn("no-equals\nkey=value\n"); err != nil {
		t.Fatal(err)
	}
	if sess.Context["key"] != "value" {
		t.Errorf("context[key] = %q", sess.Context["key"])
	}
}

func TestSessionFSNodeEmptyCtl(t *testing.T) {
	srv, _ := newTestServer(t)
	sess, _ := srv.NewSession("alice")
	node := sess.node
	// Writing empty string to ctl should be a no-op
	if err := node.Children["ctl"].WriteFn("   "); err != nil {
		t.Fatal(err)
	}
	if len(sess.Messages) != 0 {
		t.Error("empty write should not add messages")
	}
	// ReadFn with no messages returns empty string
	if node.Children["ctl"].ReadFn() != "" {
		t.Error("ctl ReadFn should be empty with no messages")
	}
	// After an exchange, ReadFn returns the answer
	if err := node.Children["ctl"].WriteFn("hello"); err != nil {
		t.Fatal(err)
	}
	if got := node.Children["ctl"].ReadFn(); !strings.Contains(got, "says: hello") {
		t.Errorf("ctl ReadFn = %q", got)
	}
}
