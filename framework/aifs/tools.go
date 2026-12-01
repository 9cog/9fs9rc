package aifs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// Embedder is implemented by backends that can turn text into vectors.
type Embedder interface {
	Embed(ctx context.Context, model string, inputs []string) ([][]float32, error)
}

// ErrNoEmbeddings is returned when embeddings are needed and unavailable.
var ErrNoEmbeddings = errors.New("no embedding model available: set embed_model or configure one in the backend")

func (s *Server) embedModel() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.embedModelName
}

func (s *Server) embed(ctx context.Context, inputs []string) ([][]float32, error) {
	embedder, ok := s.completer().(Embedder)
	model := s.embedModel()
	if !ok || model == "" {
		return nil, ErrNoEmbeddings
	}
	vecs, err := embedder.Embed(ctx, model, inputs)
	if err != nil {
		return nil, err
	}
	if len(vecs) != len(inputs) {
		return nil, fmt.Errorf("backend returned %d embeddings for %d inputs", len(vecs), len(inputs))
	}
	return vecs, nil
}

// Complete answers a single prompt with no session and no history.
func (s *Server) Complete(ctx context.Context, prompt string) (string, error) {
	backend := s.completer()
	if backend == nil {
		return "", ErrNoBackend
	}
	return backend.Complete(ctx, s.models.Active(), []Message{{Role: "user", Content: prompt}})
}

// ragChunkSize is the target size of a document chunk, in bytes.
const ragChunkSize = 1200

// ragTopK is how many chunks a search returns and a query is answered from.
const ragTopK = 4

type ragChunk struct {
	Doc  string    `json:"doc"`
	Seq  int       `json:"seq"`
	Text string    `json:"text"`
	Vec  []float32 `json:"vec"`
}

// RAG is a small document store searched by embedding similarity.
type RAG struct {
	mu     sync.RWMutex
	chunks []ragChunk
}

// RAGHit is one search result.
type RAGHit struct {
	Doc   string
	Seq   int
	Text  string
	Score float64
}

// splitChunks cuts text into chunks of about ragChunkSize bytes, keeping
// paragraphs whole where they fit.
func splitChunks(text string) []string {
	var chunks []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			chunks = append(chunks, s)
		}
		cur.Reset()
	}
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		if cur.Len() > 0 && cur.Len()+len(para)+2 > ragChunkSize {
			flush()
		}
		// A paragraph longer than a chunk is cut on rune boundaries.
		for len(para) > ragChunkSize {
			cut := ragChunkSize
			for cut > 0 && !utf8.RuneStart(para[cut]) {
				cut--
			}
			chunks = append(chunks, para[:cut])
			para = para[cut:]
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
		}
		cur.WriteString(para)
	}
	flush()
	return chunks
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// RAGAdd indexes a document, replacing any earlier one of the same name,
// and returns the number of chunks stored.
func (s *Server) RAGAdd(ctx context.Context, name, text string) (int, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "\n\t") {
		return 0, errors.New("the first line must be the document's name")
	}
	texts := splitChunks(text)
	if len(texts) == 0 {
		return 0, fmt.Errorf("%s: document is empty", name)
	}
	vecs, err := s.embed(ctx, texts)
	if err != nil {
		return 0, err
	}
	s.rag.mu.Lock()
	kept := s.rag.chunks[:0:0]
	for _, c := range s.rag.chunks {
		if c.Doc != name {
			kept = append(kept, c)
		}
	}
	for i, t := range texts {
		kept = append(kept, ragChunk{Doc: name, Seq: i, Text: t, Vec: vecs[i]})
	}
	s.rag.chunks = kept
	s.rag.mu.Unlock()
	s.changed()
	return len(texts), nil
}

// RAGRemove deletes a document from the index.
func (s *Server) RAGRemove(name string) error {
	s.rag.mu.Lock()
	kept := s.rag.chunks[:0:0]
	for _, c := range s.rag.chunks {
		if c.Doc != name {
			kept = append(kept, c)
		}
	}
	removed := len(kept) != len(s.rag.chunks)
	s.rag.chunks = kept
	s.rag.mu.Unlock()
	if !removed {
		return fmt.Errorf("no document named %q", name)
	}
	s.changed()
	return nil
}

// RAGDocs lists the indexed documents with their chunk counts.
func (s *Server) RAGDocs() string {
	s.rag.mu.RLock()
	defer s.rag.mu.RUnlock()
	counts := make(map[string]int)
	var names []string
	for _, c := range s.rag.chunks {
		if counts[c.Doc] == 0 {
			names = append(names, c.Doc)
		}
		counts[c.Doc]++
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s\t%d\n", n, counts[n])
	}
	return b.String()
}

// RAGSearch returns the chunks most similar to the question.
func (s *Server) RAGSearch(ctx context.Context, question string) ([]RAGHit, error) {
	s.rag.mu.RLock()
	empty := len(s.rag.chunks) == 0
	s.rag.mu.RUnlock()
	if empty {
		return nil, errors.New("no documents indexed: write one to rag/add first")
	}
	vecs, err := s.embed(ctx, []string{question})
	if err != nil {
		return nil, err
	}
	s.rag.mu.RLock()
	hits := make([]RAGHit, 0, len(s.rag.chunks))
	for _, c := range s.rag.chunks {
		hits = append(hits, RAGHit{Doc: c.Doc, Seq: c.Seq, Text: c.Text, Score: cosine(vecs[0], c.Vec)})
	}
	s.rag.mu.RUnlock()
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > ragTopK {
		hits = hits[:ragTopK]
	}
	return hits, nil
}

// RAGQuery answers a question from the indexed documents and names the
// passages it was given.
func (s *Server) RAGQuery(ctx context.Context, question string) (string, error) {
	backend := s.completer()
	if backend == nil {
		return "", ErrNoBackend
	}
	hits, err := s.RAGSearch(ctx, question)
	if err != nil {
		return "", err
	}
	var passages, sources strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&passages, "[%d] %s (part %d)\n%s\n\n", i+1, h.Doc, h.Seq+1, h.Text)
		fmt.Fprintf(&sources, "[%d] %s part %d (%.3f)\n", i+1, h.Doc, h.Seq+1, h.Score)
	}
	reply, err := backend.Complete(ctx, s.models.Active(), []Message{
		{Role: "system", Content: "Answer the question using only the passages below. Cite them by number. " +
			"If they do not contain the answer, say so.\n\n" + passages.String()},
		{Role: "user", Content: question},
	})
	if err != nil {
		return "", err
	}
	return strings.TrimRight(reply, "\n") + "\n\nsources:\n" + sources.String(), nil
}

// userFile is a file whose answer is kept per user: write the input, then
// read the result back, possibly with a separate open as a shell does.
func userFile(name string, run func(user, input string) (string, error)) *FSNode {
	var mu sync.Mutex
	answers := make(map[string]string)
	node := rwfile(name, func() string { return "" }, nil)
	node.OpenFn = func(user string) (*FSNode, error) {
		return &FSNode{Name: name, Mode: node.Mode, Path: node.Path,
			ReadFn: func() string {
				mu.Lock()
				defer mu.Unlock()
				return answers[user]
			},
			WriteFn: func(data string) error {
				input := strings.TrimSpace(data)
				if input == "" {
					return nil
				}
				out, err := run(user, input)
				if err != nil {
					return err
				}
				mu.Lock()
				answers[user] = out
				mu.Unlock()
				return nil
			},
		}, nil
	}
	return node
}

// closeFile is a file for input that can be far larger than one 9P
// message: everything written to one open file is collected and handed to
// run when the file is closed. Reading the file afterwards reports how
// that went ("error: ..." on failure), per user, since a failure at close
// is easy to miss.
func closeFile(name string, run func(user, input string) (string, error)) *FSNode {
	var mu sync.Mutex
	results := make(map[string]string)
	node := rwfile(name, func() string { return "" }, nil)
	node.OpenFn = func(user string) (*FSNode, error) {
		var buf strings.Builder
		var bufMu sync.Mutex
		return &FSNode{Name: name, Mode: node.Mode, Path: node.Path,
			ReadFn: func() string {
				mu.Lock()
				defer mu.Unlock()
				return results[user]
			},
			WriteFn: func(data string) error {
				bufMu.Lock()
				defer bufMu.Unlock()
				if buf.Len()+len(data) > 16<<20 {
					return errors.New("input larger than 16 MB")
				}
				buf.WriteString(data)
				return nil
			},
			CloseFn: func() error {
				bufMu.Lock()
				input := buf.String()
				bufMu.Unlock()
				if strings.TrimSpace(input) == "" {
					return nil // opened only for reading
				}
				result, err := run(user, input)
				if err != nil {
					result = fmt.Sprintf("error: %v\n", err)
				}
				mu.Lock()
				results[user] = result
				mu.Unlock()
				return err
			},
		}, nil
	}
	return node
}

// toolNodes adds the stateless AI files: complete, embed and rag.
func toolNodes(srv *Server, root *FSNode) {
	ctx := context.Background()
	root.Children["complete"] = userFile("complete", func(_, prompt string) (string, error) {
		reply, err := srv.Complete(ctx, prompt)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(reply, "\n") + "\n", nil
	})
	root.Children["embed"] = userFile("embed", func(_, text string) (string, error) {
		vecs, err := srv.embed(ctx, []string{text})
		if err != nil {
			return "", err
		}
		parts := make([]string, len(vecs[0]))
		for i, v := range vecs[0] {
			parts[i] = fmt.Sprintf("%g", v)
		}
		return strings.Join(parts, " ") + "\n", nil
	})

	rag := dir("rag")
	rag.Children["docs"] = file("docs", func() string { return srv.RAGDocs() })
	rag.Children["search"] = userFile("search", func(_, q string) (string, error) {
		hits, err := srv.RAGSearch(ctx, q)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, h := range hits {
			fmt.Fprintf(&b, "%.3f\t%s part %d\n%s\n\n", h.Score, h.Doc, h.Seq+1, h.Text)
		}
		return b.String(), nil
	})
	rag.Children["query"] = userFile("query", func(_, q string) (string, error) {
		return srv.RAGQuery(ctx, q)
	})
	rag.Children["ctl"] = rwfile("ctl",
		func() string { return "remove name\n" },
		func(data string) error {
			cmd, name, _ := strings.Cut(strings.TrimSpace(data), " ")
			if cmd != "remove" || strings.TrimSpace(name) == "" {
				return errors.New("usage: remove name")
			}
			return srv.RAGRemove(strings.TrimSpace(name))
		},
	)

	// The first line of what is written to add is the document's name.
	add := closeFile("add", func(_, doc string) (string, error) {
		name, text, _ := strings.Cut(doc, "\n")
		n, err := srv.RAGAdd(ctx, name, text)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("added %s: %d chunks\n", strings.TrimSpace(name), n), nil
	})
	rag.Children["add"] = add
	root.Children["rag"] = rag
}
