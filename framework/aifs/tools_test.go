package aifs

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rminnich/go9p"
)

func toolsServer(t *testing.T, stateFile string) *Server {
	t.Helper()
	ts := fakeOpenAI(t)
	t.Setenv("AIFS_TEST_KEY", "sekrit")
	cfg := DefaultConfig()
	cfg.Backend = BackendConfig{BaseURL: ts.URL + "/v1", APIKeyEnv: "AIFS_TEST_KEY"}
	cfg.StateFile = stateFile
	srv := NewServer(cfg)
	if err := srv.SyncModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	return srv
}

const (
	plan9Doc = "plan9-notes\nPlan 9 from Bell Labs is a distributed operating system.\n\n" +
		"The 9P protocol presents every resource as a file, so the namespace is the interface.\n"
	bakingDoc = "baking\nSourdough bread needs flour, water, salt and a lively starter.\n\n" +
		"Proof the dough overnight in the fridge for a tangier loaf.\n"
)

func TestSplitChunks(t *testing.T) {
	if got := splitChunks("  \n\n \n"); len(got) != 0 {
		t.Errorf("blank text gave %d chunks", len(got))
	}
	if got := splitChunks("one\n\ntwo\n\nthree"); len(got) != 1 || got[0] != "one\n\ntwo\n\nthree" {
		t.Errorf("short paragraphs not packed together: %q", got)
	}
	long := strings.Repeat("é", ragChunkSize) // 2 bytes each: must not cut a rune in half
	chunks := splitChunks("intro\n\n" + long + "\n\noutro")
	if len(chunks) < 3 {
		t.Fatalf("long paragraph gave %d chunks", len(chunks))
	}
	var joined strings.Builder
	for _, c := range chunks {
		if len(c) > ragChunkSize {
			t.Errorf("chunk of %d bytes exceeds the limit", len(c))
		}
		if strings.ContainsRune(c, '�') {
			t.Error("chunk boundary split a character")
		}
		joined.WriteString(c)
	}
	if strings.Count(joined.String(), "é") != ragChunkSize {
		t.Error("text lost while chunking")
	}
}

func TestToolsOverNineP(t *testing.T) {
	srv := toolsServer(t, "")
	c := mount9P(t, serve9P(t, srv), "alice")

	if err := write9P(t, c, "complete", "say hi\n"); err != nil {
		t.Fatal(err)
	}
	if got := read9P(t, c, "complete"); got != "[claude:claude-sonnet-5-5] 1 messages; last: say hi\n" {
		t.Errorf("complete = %q", got)
	}
	if len(srv.ListSessions()) != 0 {
		t.Error("complete created a session")
	}

	if err := write9P(t, c, "embed", "the quick brown fox"); err != nil {
		t.Fatal(err)
	}
	if fields := strings.Fields(read9P(t, c, "embed")); len(fields) != 64 {
		t.Errorf("embed returned %d numbers, want 64", len(fields))
	}

	// Nothing indexed yet: searching says so instead of returning nothing.
	if err := write9P(t, c, "rag/search", "anything"); err == nil || !strings.Contains(err.Error(), "no documents") {
		t.Errorf("search of empty index: err = %v", err)
	}

	for _, doc := range []string{plan9Doc, bakingDoc} {
		if err := write9P(t, c, "rag/add", doc); err != nil {
			t.Fatal(err)
		}
	}
	if got := read9P(t, c, "rag/add"); got != "added baking: 1 chunks\n" {
		t.Errorf("rag/add result = %q", got)
	}
	if got := read9P(t, c, "rag/docs"); got != "baking\t1\nplan9-notes\t1\n" {
		t.Errorf("rag/docs = %q", got)
	}

	if err := write9P(t, c, "rag/search", "which protocol presents a resource as a file?"); err != nil {
		t.Fatal(err)
	}
	search := read9P(t, c, "rag/search")
	if first := strings.SplitN(search, "\n", 2)[0]; !strings.Contains(first, "plan9-notes") {
		t.Errorf("best hit is not the Plan 9 document:\n%s", search)
	}

	if err := write9P(t, c, "rag/query", "how long should sourdough dough proof?"); err != nil {
		t.Fatal(err)
	}
	answer := read9P(t, c, "rag/query")
	// The model was given the passages (the fake echoes its system
	// message), the best one first, and the sources are listed.
	if !strings.Contains(answer, "system: Answer the question using only the passages below") ||
		!strings.Contains(answer, "[1] baking (part 1)\nSourdough bread") {
		t.Errorf("passages not sent to the model:\n%s", answer)
	}
	if !strings.Contains(answer, "\nsources:\n[1] baking part 1 (") {
		t.Errorf("sources missing:\n%s", answer)
	}

	// Another user does not see alice's results.
	bob := mount9P(t, serve9P(t, srv), "bob")
	if got := read9P(t, bob, "rag/query") + read9P(t, bob, "complete"); got != "" {
		t.Errorf("bob sees alice's results: %q", got)
	}

	// Re-adding a document replaces it; removing takes it out of the index.
	if err := write9P(t, c, "rag/add", "baking\nNow about cakes instead.\n"); err != nil {
		t.Fatal(err)
	}
	if got := read9P(t, c, "rag/docs"); got != "baking\t1\nplan9-notes\t1\n" {
		t.Errorf("after re-add, docs = %q", got)
	}
	if err := write9P(t, c, "rag/ctl", "remove baking"); err != nil {
		t.Fatal(err)
	}
	if err := write9P(t, c, "rag/ctl", "remove baking"); err == nil {
		t.Error("removing a missing document succeeded")
	}
	if got := read9P(t, c, "rag/docs"); got != "plan9-notes\t1\n" {
		t.Errorf("after remove, docs = %q", got)
	}
}

// A document bigger than one 9P message arrives as several writes and must
// still be indexed as one document.
func TestRAGAddLargeDocument(t *testing.T) {
	srv := toolsServer(t, "")
	c := mount9P(t, serve9P(t, srv), "alice") // msize 8192
	var doc strings.Builder
	doc.WriteString("big\n")
	for i := 0; i < 400; i++ {
		doc.WriteString("Paragraph about distributed systems and namespaces, number " + strings.Repeat("x", i%7) + ".\n\n")
	}
	doc.WriteString("The secret marker is zanzibar.\n")
	if doc.Len() < 3*8192 {
		t.Fatalf("test document too small: %d bytes", doc.Len())
	}
	f, err := c.FOpen("rag/add", go9p.OWRITE)
	if err != nil {
		t.Fatal(err)
	}
	// Like write(2), one client Write sends at most one 9P message.
	writes := 0
	for data := []byte(doc.String()); len(data) > 0; writes++ {
		n, err := f.Write(data)
		if err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if writes < 3 {
		t.Fatalf("document went out in %d writes; the test needs several", writes)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	docs := read9P(t, c, "rag/docs")
	if !strings.HasPrefix(docs, "big\t") || strings.Count(docs, "\n") != 1 || docs == "big\t1\n" {
		t.Fatalf("large document not indexed as one multi-chunk document: %q", docs)
	}
	if err := write9P(t, c, "rag/search", "secret marker zanzibar"); err != nil {
		t.Fatal(err)
	}
	// The best hit is everything before the second result's header line.
	got := read9P(t, c, "rag/search")
	best := got
	if parts := strings.SplitN(got, "\tbig part", 3); len(parts) == 3 {
		best = parts[0] + parts[1]
	}
	if !strings.Contains(best, "zanzibar") {
		t.Errorf("the end of the document is not the best hit:\n%.300s", got)
	}
}

func TestRAGErrorsAreReported(t *testing.T) {
	srv, _ := newTestServer(t) // echo backend: cannot embed
	c := mount9P(t, serve9P(t, srv), "alice")
	if err := write9P(t, c, "embed", "text"); err == nil || !strings.Contains(err.Error(), "no embedding model") {
		t.Errorf("embed err = %v", err)
	}
	// The failure happens at close, so it must also be readable afterwards.
	write9P(t, c, "rag/add", plan9Doc)
	if got := read9P(t, c, "rag/add"); !strings.HasPrefix(got, "error: no embedding model") {
		t.Errorf("rag/add result = %q", got)
	}
	if got := read9P(t, c, "rag/docs"); got != "" {
		t.Errorf("failed add left documents: %q", got)
	}
	srv2 := toolsServer(t, "")
	c2 := mount9P(t, serve9P(t, srv2), "alice")
	write9P(t, c2, "rag/add", "\njust text, no name line")
	if got := read9P(t, c2, "rag/add"); !strings.Contains(got, "first line must be the document's name") {
		t.Errorf("nameless add result = %q", got)
	}
}

func TestRAGSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	srv := toolsServer(t, path)
	if _, err := srv.RAGAdd(context.Background(), "plan9-notes", plan9Doc); err != nil {
		t.Fatal(err)
	}
	srv2 := toolsServer(t, path)
	if err := srv2.LoadState(); err != nil {
		t.Fatal(err)
	}
	hits, err := srv2.RAGSearch(context.Background(), "9P protocol file")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Doc != "plan9-notes" || hits[0].Score <= 0 {
		t.Errorf("hits after restart = %+v", hits)
	}
}
