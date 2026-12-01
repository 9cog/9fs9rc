package aifs

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FSNode represents a node in the synthetic AI filesystem tree.
type FSNode struct {
	Name     string
	Mode     uint32
	Path     uint64 // unique, stable identifier (the 9P qid path)
	Owner    string // if set, only this user may enter or open the node
	Children map[string]*FSNode
	ReadFn   func() string
	WriteFn  func(data string) error

	// OpenFn, if set, runs on every open and returns the node that serves
	// that open's reads and writes. It is what gives clone files their
	// per-open state.
	OpenFn func(user string) (*FSNode, error)
	// ReadAtFn, if set, replaces ReadFn for files whose content arrives
	// over time: it may block until data at offset exists, and returns no
	// data at the end of the file.
	ReadAtFn func(offset uint64, count uint32) ([]byte, error)
	// CloseFn, if set, runs when an open of the node is closed.
	CloseFn func() error
	// LookupFn and ListFn supply children that come and go at runtime.
	LookupFn func(name string) *FSNode
	ListFn   func() []*FSNode
}

const (
	ModeDir  = 0040000 | 0555
	ModeFile = 0444
	ModeRW   = 0666
)

// ErrPermission is returned when a user may not access a node.
var ErrPermission = errors.New("permission denied")

var nextPath atomic.Uint64

// IsDir reports whether the node is a directory.
func (n *FSNode) IsDir() bool { return n.Mode&0040000 != 0 }

// CanAccess reports whether user may enter or open the node.
func (n *FSNode) CanAccess(user string) bool { return n.Owner == "" || n.Owner == user }

// Walk returns the named child, or nil.
func (n *FSNode) Walk(name string) *FSNode {
	if c, ok := n.Children[name]; ok {
		return c
	}
	if n.LookupFn != nil {
		return n.LookupFn(name)
	}
	return nil
}

// List returns the node's children: static ones sorted by name, then
// dynamic ones in the order ListFn gives them.
func (n *FSNode) List() []*FSNode {
	out := make([]*FSNode, 0, len(n.Children))
	for _, c := range n.Children {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if n.ListFn != nil {
		out = append(out, n.ListFn()...)
	}
	return out
}

// Open returns the node that serves I/O for one open of n by user.
func (n *FSNode) Open(user string) (*FSNode, error) {
	if !n.CanAccess(user) {
		return nil, ErrPermission
	}
	if n.OpenFn != nil {
		return n.OpenFn(user)
	}
	return n, nil
}

// Lookup resolves a slash-separated path below n, checking access for user
// at every step.
func (n *FSNode) Lookup(user, path string) (*FSNode, error) {
	cur := n
	for _, name := range strings.Split(strings.Trim(path, "/"), "/") {
		if name == "" {
			continue
		}
		if !cur.CanAccess(user) {
			return nil, ErrPermission
		}
		if cur = cur.Walk(name); cur == nil {
			return nil, fmt.Errorf("%s: file not found", path)
		}
	}
	return cur, nil
}

// FSTree builds the complete AI filesystem tree from a server instance.
func FSTree(srv *Server) *FSNode {
	root := dir("ai")

	features := dir("features")
	for _, f := range []struct{ name, typ, desc, path string }{
		{"chat", "conversational", "Multi-turn conversation with session state", "sessions/clone"},
		{"complete", "completion", "One-shot answer to a prompt, no session", "complete"},
		{"embed", "embeddings", "Text to embedding vector", "embed"},
		{"rag", "retrieval-augmented-generation", "Answer questions from indexed documents (embedding similarity)", "rag/"},
	} {
		f := f
		features.Children[f.name] = file(f.name, func() string {
			return fmt.Sprintf("name: %s\ntype: %s\ndescription: %s\npath: %s\n", f.name, f.typ, f.desc, f.path)
		})
	}
	root.Children["features"] = features

	// sessions/clone follows the /net/tcp/clone convention: each open
	// allocates a session owned by the opening user, and reading that open
	// file returns the new session's ID. Per-open state means concurrent
	// clients can never see each other's ID.
	sessions := dir("sessions")
	clone := file("clone", func() string { return "" })
	clone.OpenFn = func(user string) (*FSNode, error) {
		if user == "" {
			user = "anonymous"
		}
		sess, err := srv.NewSession(user)
		if err != nil {
			return nil, err
		}
		id := strconv.FormatUint(sess.ID, 10) + "\n"
		return &FSNode{Name: "clone", Mode: ModeFile, Path: clone.Path, ReadFn: func() string { return id }}, nil
	}
	sessions.Children["clone"] = clone
	sessions.LookupFn = func(name string) *FSNode {
		id, err := strconv.ParseUint(name, 10, 64)
		if err != nil {
			return nil
		}
		sess, ok := srv.GetSession(id)
		if !ok {
			return nil
		}
		return sess.node
	}
	sessions.ListFn = func() []*FSNode {
		list := srv.ListSessions()
		nodes := make([]*FSNode, 0, len(list))
		for _, sess := range list {
			nodes = append(nodes, sess.node)
		}
		return nodes
	}
	root.Children["sessions"] = sessions

	models := dir("models")
	models.Children["list"] = file("list", func() string { return srv.models.List() })
	models.Children["active"] = rwfile("active",
		func() string { return srv.models.Active() + "\n" },
		func(data string) error {
			if err := srv.models.SetActive(strings.TrimSpace(data)); err != nil {
				return err
			}
			srv.changed()
			return nil
		},
	)
	root.Children["models"] = models

	if srv.config.EnableKnowledge {
		knowledge := dir("knowledge")
		knowledge.Children["stats"] = file("stats", func() string { return srv.graph.Stats() })
		// ctl is the write side: one "node ..." or "link ..." command per
		// line; reading it documents the syntax.
		knowledge.Children["ctl"] = rwfile("ctl",
			func() string {
				return "node TypeName name [strength confidence]\nlink TypeName id id... [tv strength confidence]\ninfer [limit]\nstimulate id [amount]\ntick\n"
			},
			func(data string) error {
				var firstErr error
				for _, line := range strings.Split(data, "\n") {
					if strings.TrimSpace(line) == "" {
						continue
					}
					if _, err := srv.graph.Exec(line); err != nil && firstErr == nil {
						firstErr = err
					}
				}
				srv.changed()
				return firstErr
			},
		)
		// attention shows what the graph is currently focused on.
		knowledge.Children["attention"] = file("attention", func() string { return srv.graph.AttentionReport(20) })
		knowledge.Children["concepts"] = file("concepts", func() string {
			return strings.Join(srv.graph.ListConcepts(), "\n") + "\n"
		})
		knowledge.Children["relations"] = file("relations", func() string {
			var b strings.Builder
			for _, typ := range []AtomType{InheritanceLink, SimilarityLink, EvaluationLink, MemberLink, ListLink} {
				for _, link := range srv.graph.GetByType(typ) {
					fmt.Fprintf(&b, "%d\t%s\n", link.ID, srv.graph.Describe(link))
				}
			}
			return b.String()
		})
		// query keeps one result per user, so `echo q > query; cat query`
		// works from a shell without users seeing each other's answers.
		var queryMu sync.Mutex
		answers := make(map[string]string)
		query := rwfile("query", func() string { return "" }, nil)
		query.OpenFn = func(user string) (*FSNode, error) {
			return &FSNode{Name: "query", Mode: ModeRW, Path: query.Path,
				ReadFn: func() string {
					queryMu.Lock()
					defer queryMu.Unlock()
					return answers[user]
				},
				WriteFn: func(data string) error {
					parts := strings.Fields(data)
					if len(parts) < 2 {
						return fmt.Errorf("query format: TypeName target_id [slot]")
					}
					targetID, err := strconv.ParseUint(parts[1], 10, 64)
					if err != nil {
						return err
					}
					slot := -1
					if len(parts) >= 3 {
						slot, err = strconv.Atoi(parts[2])
						if err != nil {
							return err
						}
					}
					var linkType AtomType
					switch parts[0] {
					case "InheritanceLink":
						linkType = InheritanceLink
					case "SimilarityLink":
						linkType = SimilarityLink
					case "EvaluationLink":
						linkType = EvaluationLink
					case "MemberLink":
						linkType = MemberLink
					default:
						return fmt.Errorf("unknown link type: %s", parts[0])
					}
					results := srv.graph.Query(linkType, targetID, slot)
					var b strings.Builder
					for _, r := range results {
						fmt.Fprintf(&b, "%s\n", r)
					}
					queryMu.Lock()
					answers[user] = b.String()
					queryMu.Unlock()
					return nil
				}}, nil
		}
		knowledge.Children["query"] = query
		root.Children["knowledge"] = knowledge
	}

	if srv.config.EnableTopology {
		topology := dir("topology")
		topology.Children["vertices"] = file("vertices", func() string { return srv.topology.ListVertices() })
		topology.Children["edges"] = file("edges", func() string { return srv.topology.ListEdges() })
		topology.Children["cells"] = file("cells", func() string { return srv.topology.ListCells() })
		topology.Children["lifecycle"] = rwfile("lifecycle",
			func() string { return srv.topology.LifecycleStatus() },
			func(data string) error {
				phase := strings.TrimSpace(data)
				for p, name := range phaseNames {
					if name == phase {
						srv.topology.SetPhase(p)
						srv.changed()
						return nil
					}
				}
				return fmt.Errorf("unknown phase: %s", phase)
			},
		)
		// json is the whole topology in the format 120c reads; import
		// takes a document in the same format back (see topology_io.go).
		topology.Children["json"] = file("json", func() string { return srv.topology.ExportJSON() })
		topology.Children["ctl"] = rwfile("ctl",
			func() string { return "name vertex ID label\nname cell ID label\nweight FROM TO value\n" },
			func(data string) error {
				var firstErr error
				for _, line := range strings.Split(data, "\n") {
					if strings.TrimSpace(line) == "" {
						continue
					}
					if err := srv.topology.Exec(line); err != nil && firstErr == nil {
						firstErr = err
					}
				}
				srv.changed()
				return firstErr
			},
		)
		topology.Children["import"] = closeFile("import", func(_, doc string) (string, error) {
			result, err := srv.topology.Import([]byte(doc))
			if err == nil {
				srv.changed()
			}
			return result, err
		})
		root.Children["topology"] = topology
	}

	toolNodes(srv, root)

	// config is read-only; the model for new sessions is models/active.
	root.Children["config"] = file("config", func() string {
		backend := srv.config.Backend.BaseURL
		if backend == "" {
			backend = "none"
		}
		return fmt.Sprintf("listen: %s\nbackend: %s\nmax_sessions: %d\nknowledge: %v\ntopology: %v\n",
			srv.config.ListenAddr, backend, srv.config.MaxSessions,
			srv.config.EnableKnowledge, srv.config.EnableTopology)
	})
	return root
}

// sessionFSNode creates the filesystem subtree for a session. The directory
// is owned by the session's user and closed to everyone else.
func sessionFSNode(srv *Server, sess *Session) *FSNode {
	d := dir(strconv.FormatUint(sess.ID, 10))
	d.Mode = 0040000 | 0700
	d.Owner = sess.User
	// Writing a query to ctl blocks until the model has answered; reading
	// ctl returns the latest answer.
	d.Children["ctl"] = rwfile("ctl",
		func() string {
			if reply := sess.LastReply(); reply != "" {
				return reply + "\n"
			}
			return ""
		},
		func(data string) error {
			query := strings.TrimSpace(data)
			if query == "" {
				return nil
			}
			_, err := srv.Ask(context.Background(), sess, query)
			return err
		},
	)
	// stream is ctl without the wait: writing a query returns at once, and
	// reading then follows the reply as the model produces it. Each open
	// follows the reply that was current when it was opened (or that it
	// started itself).
	stream := rwfile("stream", func() string { return "" }, nil)
	stream.OpenFn = func(string) (*FSNode, error) {
		var mu sync.Mutex
		cur := sess.currentStream()
		return &FSNode{Name: "stream", Mode: stream.Mode, Path: stream.Path,
			ReadAtFn: func(offset uint64, count uint32) ([]byte, error) {
				mu.Lock()
				following := cur
				mu.Unlock()
				if following == nil {
					return nil, nil
				}
				return following.ReadAt(offset, count)
			},
			WriteFn: func(data string) error {
				query := strings.TrimSpace(data)
				if query == "" {
					return nil
				}
				started, err := srv.AskStream(sess, query)
				if err != nil {
					return err
				}
				mu.Lock()
				cur = started
				mu.Unlock()
				return nil
			},
		}, nil
	}
	d.Children["stream"] = stream
	d.Children["history"] = file("history", func() string { return sess.History() })
	d.Children["context"] = rwfile("context",
		func() string {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			keys := make([]string, 0, len(sess.Context))
			for k := range sess.Context {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var b strings.Builder
			for _, k := range keys {
				fmt.Fprintf(&b, "%s=%s\n", k, sess.Context[k])
			}
			return b.String()
		},
		func(data string) error {
			for _, line := range strings.Split(data, "\n") {
				parts := strings.SplitN(strings.TrimSpace(line), "=", 2)
				if len(parts) == 2 {
					sess.SetContext(parts[0], parts[1])
				}
			}
			srv.changed()
			return nil
		},
	)
	d.Children["model"] = rwfile("model",
		func() string {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return sess.Model + "\n"
		},
		func(data string) error {
			name := strings.TrimSpace(data)
			if _, ok := srv.models.Get(name); !ok {
				return fmt.Errorf("model %q not found", name)
			}
			sess.SetModel(name)
			srv.changed()
			return nil
		},
	)
	d.Children["meta"] = file("meta", func() string { return sess.Meta() })
	for _, c := range d.Children {
		c.Owner = sess.User
		c.Mode &^= 0077
	}
	return d
}

func dir(name string) *FSNode {
	return &FSNode{Name: name, Mode: ModeDir, Path: nextPath.Add(1), Children: make(map[string]*FSNode)}
}

func file(name string, readFn func() string) *FSNode {
	return &FSNode{Name: name, Mode: ModeFile, Path: nextPath.Add(1), ReadFn: readFn}
}

func rwfile(name string, readFn func() string, writeFn func(string) error) *FSNode {
	return &FSNode{Name: name, Mode: ModeRW, Path: nextPath.Add(1), ReadFn: readFn, WriteFn: writeFn}
}

func (n *FSNode) Stat() string {
	modeStr := "-"
	if n.Mode&0040000 != 0 {
		modeStr = "d"
	}
	if n.Mode&0400 != 0 {
		modeStr += "r"
	} else {
		modeStr += "-"
	}
	if n.Mode&0200 != 0 {
		modeStr += "w"
	} else {
		modeStr += "-"
	}
	size := 0
	if n.ReadFn != nil {
		size = len(n.ReadFn())
	}
	return fmt.Sprintf("%s %8d %s %s", modeStr, size, time.Now().Format("Jan _2 15:04"), n.Name)
}
