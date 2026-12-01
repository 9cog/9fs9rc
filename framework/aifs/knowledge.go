package aifs

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// TruthValue represents probabilistic belief (OpenCog-inspired).
type TruthValue struct {
	Strength   float64 `json:"strength"`
	Confidence float64 `json:"confidence"`
}

func (tv TruthValue) String() string {
	return fmt.Sprintf("<%.3f, %.3f>", tv.Strength, tv.Confidence)
}

// evidenceK is the PLN "personality" constant relating confidence to an
// evidence count: c = n / (n + k).
const evidenceK = 1.0

// maxConfidence keeps the evidence count finite for near-certain beliefs.
const maxConfidence = 0.9999

func (tv TruthValue) evidence() float64 {
	c := math.Min(math.Max(tv.Confidence, 0), maxConfidence)
	return evidenceK * c / (1 - c)
}

// Merge revises two independent estimates of the same belief (PLN revision):
// evidence counts add, so agreeing observations raise confidence, and
// strength is the evidence-weighted mean.
func (tv TruthValue) Merge(other TruthValue) TruthValue {
	n1, n2 := tv.evidence(), other.evidence()
	n := n1 + n2
	if n == 0 {
		return TruthValue{Strength: 0.5, Confidence: 0}
	}
	return TruthValue{
		Strength:   (tv.Strength*n1 + other.Strength*n2) / n,
		Confidence: n / (n + evidenceK),
	}
}

type AtomType int

const (
	ConceptNode AtomType = iota
	PredicateNode
	VariableNode
	NumberNode
	InheritanceLink
	SimilarityLink
	EvaluationLink
	MemberLink
	ListLink
)

var atomTypeNames = map[AtomType]string{
	ConceptNode: "ConceptNode", PredicateNode: "PredicateNode",
	VariableNode: "VariableNode", NumberNode: "NumberNode",
	InheritanceLink: "InheritanceLink", SimilarityLink: "SimilarityLink",
	EvaluationLink: "EvaluationLink", MemberLink: "MemberLink",
	ListLink: "ListLink",
}

func (t AtomType) String() string {
	if name, ok := atomTypeNames[t]; ok {
		return name
	}
	return fmt.Sprintf("AtomType(%d)", int(t))
}

// MarshalText stores atom types by name, so saved state survives changes
// to the numbering.
func (t AtomType) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

func (t *AtomType) UnmarshalText(text []byte) error {
	typ, ok := ParseAtomType(string(text))
	if !ok {
		return fmt.Errorf("unknown atom type %q", text)
	}
	*t = typ
	return nil
}

type Atom struct {
	ID       uint64     `json:"id"`
	Type     AtomType   `json:"type"`
	Name     string     `json:"name"`
	TV       TruthValue `json:"truth_value"`
	Outgoing []uint64   `json:"outgoing,omitempty"`
	// STI is the atom's short-term importance (see cognition.go).
	STI float64 `json:"sti,omitempty"`
	// Inferred marks links derived by Infer rather than asserted.
	Inferred bool `json:"inferred,omitempty"`
}

func (a *Atom) IsNode() bool { return a.Type <= NumberNode }
func (a *Atom) IsLink() bool { return a.Type > NumberNode }

func (a *Atom) String() string {
	if a.IsNode() {
		return fmt.Sprintf("(%s \"%s\" %s)", a.Type, a.Name, a.TV)
	}
	return fmt.Sprintf("(%s %v %s)", a.Type, a.Outgoing, a.TV)
}

type KnowledgeGraph struct {
	mu       sync.RWMutex
	atoms    map[uint64]*Atom
	byName   map[string][]*Atom
	byType   map[AtomType][]*Atom
	incoming map[uint64][]*Atom
	nextID   uint64
}

func NewKnowledgeGraph() *KnowledgeGraph {
	return &KnowledgeGraph{
		atoms: make(map[uint64]*Atom), byName: make(map[string][]*Atom),
		byType: make(map[AtomType][]*Atom), incoming: make(map[uint64][]*Atom),
		nextID: 1,
	}
}

func (g *KnowledgeGraph) AddNode(typ AtomType, name string, tv TruthValue) *Atom {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, existing := range g.byName[name] {
		if existing.Type == typ {
			existing.TV = existing.TV.Merge(tv)
			return existing
		}
	}
	atom := &Atom{ID: g.nextID, Type: typ, Name: name, TV: tv}
	g.nextID++
	g.atoms[atom.ID] = atom
	g.byName[name] = append(g.byName[name], atom)
	g.byType[typ] = append(g.byType[typ], atom)
	return atom
}

func (g *KnowledgeGraph) AddLink(typ AtomType, outgoing []uint64, tv TruthValue) *Atom {
	g.mu.Lock()
	defer g.mu.Unlock()
	// Asserting a link that already exists revises its truth value, as
	// AddNode does for nodes.
	for _, existing := range g.byType[typ] {
		if slices.Equal(existing.Outgoing, outgoing) {
			if existing.Inferred {
				// A stated fact replaces a derived guess outright.
				existing.TV, existing.Inferred = tv, false
			} else {
				existing.TV = existing.TV.Merge(tv)
			}
			return existing
		}
	}
	atom := &Atom{ID: g.nextID, Type: typ, Outgoing: outgoing, TV: tv}
	g.nextID++
	g.atoms[atom.ID] = atom
	g.byType[typ] = append(g.byType[typ], atom)
	for _, targetID := range outgoing {
		g.incoming[targetID] = append(g.incoming[targetID], atom)
	}
	return atom
}

func (g *KnowledgeGraph) GetAtom(id uint64) (*Atom, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	a, ok := g.atoms[id]
	return a, ok
}

func (g *KnowledgeGraph) GetByName(name string) []*Atom {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.byName[name]
}

func (g *KnowledgeGraph) GetByType(typ AtomType) []*Atom {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.byType[typ]
}

func (g *KnowledgeGraph) GetIncoming(id uint64) []*Atom {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.incoming[id]
}

func (g *KnowledgeGraph) Query(linkType AtomType, targetID uint64, slot int) []*Atom {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var results []*Atom
	for _, link := range g.byType[linkType] {
		if slot >= 0 && slot < len(link.Outgoing) {
			if link.Outgoing[slot] == targetID {
				results = append(results, link)
			}
		} else if slot < 0 {
			for _, id := range link.Outgoing {
				if id == targetID {
					results = append(results, link)
					break
				}
			}
		}
	}
	return results
}

func (g *KnowledgeGraph) Stats() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var b strings.Builder
	fmt.Fprintf(&b, "total_atoms: %d\n", len(g.atoms))
	nodes, links := 0, 0
	for _, a := range g.atoms {
		if a.IsNode() {
			nodes++
		} else {
			links++
		}
	}
	inferred := 0
	for _, a := range g.atoms {
		if a.Inferred {
			inferred++
		}
	}
	fmt.Fprintf(&b, "nodes: %d\nlinks: %d\ninferred: %d\n", nodes, links, inferred)
	fmt.Fprintf(&b, "types:\n")
	types := make([]AtomType, 0, len(g.byType))
	for typ := range g.byType {
		types = append(types, typ)
	}
	sort.Slice(types, func(i, j int) bool { return types[i] < types[j] })
	for _, typ := range types {
		atoms := g.byType[typ]
		fmt.Fprintf(&b, "  %s: %d\n", typ, len(atoms))
	}
	return b.String()
}

func (g *KnowledgeGraph) ListConcepts() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var names []string
	for _, a := range g.byType[ConceptNode] {
		names = append(names, fmt.Sprintf("%d\t%s\t%s", a.ID, a.Name, a.TV))
	}
	return names
}

// export returns a copy of every atom, ordered by ID, and the next ID.
func (g *KnowledgeGraph) export() ([]*Atom, uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	atoms := make([]*Atom, 0, len(g.atoms))
	for _, a := range g.atoms {
		c := *a
		c.Outgoing = append([]uint64(nil), a.Outgoing...)
		atoms = append(atoms, &c)
	}
	sort.Slice(atoms, func(i, j int) bool { return atoms[i].ID < atoms[j].ID })
	return atoms, g.nextID
}

// restore replaces the graph with the given atoms, rebuilding the indexes.
func (g *KnowledgeGraph) restore(atoms []*Atom, nextID uint64) error {
	fresh := NewKnowledgeGraph()
	for _, a := range atoms {
		if a == nil || a.ID == 0 {
			return fmt.Errorf("invalid atom in state")
		}
		if _, dup := fresh.atoms[a.ID]; dup {
			return fmt.Errorf("duplicate atom id %d in state", a.ID)
		}
		fresh.atoms[a.ID] = a
		if a.ID >= fresh.nextID {
			fresh.nextID = a.ID + 1
		}
	}
	for _, a := range atoms {
		fresh.byType[a.Type] = append(fresh.byType[a.Type], a)
		if a.IsNode() {
			fresh.byName[a.Name] = append(fresh.byName[a.Name], a)
		}
		for _, target := range a.Outgoing {
			if _, ok := fresh.atoms[target]; !ok {
				return fmt.Errorf("atom %d links to missing atom %d", a.ID, target)
			}
			fresh.incoming[target] = append(fresh.incoming[target], a)
		}
	}
	if nextID > fresh.nextID {
		fresh.nextID = nextID
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.atoms, g.byName, g.byType, g.incoming, g.nextID = fresh.atoms, fresh.byName, fresh.byType, fresh.incoming, fresh.nextID
	return nil
}

// ParseAtomType resolves a type name such as "ConceptNode".
func ParseAtomType(name string) (AtomType, bool) {
	for t, n := range atomTypeNames {
		if n == name {
			return t, true
		}
	}
	return 0, false
}

// Exec runs one knowledge-graph command, the write side of the filesystem:
//
//	node TypeName name [strength confidence]
//	link TypeName id id... [tv strength confidence]
//	infer [limit]
//	stimulate id [amount]
//	tick
//
// It returns the atom created, revised or stimulated, if there is one.
func (g *KnowledgeGraph) Exec(cmd string) (*Atom, error) {
	f := strings.Fields(cmd)
	if len(f) > 0 {
		switch f[0] {
		case "infer":
			limit := 0
			if len(f) == 2 {
				n, err := strconv.Atoi(f[1])
				if err != nil || n <= 0 {
					return nil, fmt.Errorf("infer limit must be a positive number")
				}
				limit = n
			} else if len(f) > 2 {
				return nil, fmt.Errorf("usage: infer [limit]")
			}
			g.Infer(limit)
			return nil, nil
		case "tick":
			if len(f) != 1 {
				return nil, fmt.Errorf("usage: tick")
			}
			g.Tick()
			return nil, nil
		case "stimulate":
			if len(f) != 2 && len(f) != 3 {
				return nil, fmt.Errorf("usage: stimulate id [amount]")
			}
			id, err := strconv.ParseUint(f[1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("bad atom id %q", f[1])
			}
			amount := 1.0
			if len(f) == 3 {
				if amount, err = strconv.ParseFloat(f[2], 64); err != nil || amount <= 0 || math.IsInf(amount, 0) {
					return nil, fmt.Errorf("amount must be a positive number")
				}
			}
			if err := g.Stimulate(id, amount); err != nil {
				return nil, err
			}
			a, _ := g.GetAtom(id)
			return a, nil
		}
	}
	if len(f) < 3 {
		return nil, fmt.Errorf("usage: node Type name [s c] | link Type id... [tv s c]")
	}
	typ, ok := ParseAtomType(f[1])
	if !ok {
		return nil, fmt.Errorf("unknown atom type: %s", f[1])
	}
	args := f[2:]
	parseTV := func(a []string) (TruthValue, error) {
		if len(a) != 2 {
			return TruthValue{}, fmt.Errorf("truth value needs strength and confidence")
		}
		s, err1 := strconv.ParseFloat(a[0], 64)
		c, err2 := strconv.ParseFloat(a[1], 64)
		if err1 != nil || err2 != nil || s < 0 || s > 1 || c < 0 || c > 1 {
			return TruthValue{}, fmt.Errorf("truth value must be two numbers in [0, 1]")
		}
		return TruthValue{Strength: s, Confidence: c}, nil
	}
	tv := TruthValue{Strength: 1, Confidence: 0.9}
	switch f[0] {
	case "node":
		isNode := typ <= NumberNode
		if !isNode {
			return nil, fmt.Errorf("%s is a link type", typ)
		}
		if len(args) == 3 {
			var err error
			if tv, err = parseTV(args[1:]); err != nil {
				return nil, err
			}
		} else if len(args) != 1 {
			return nil, fmt.Errorf("usage: node Type name [strength confidence]")
		}
		return g.AddNode(typ, args[0], tv), nil
	case "link":
		if typ <= NumberNode {
			return nil, fmt.Errorf("%s is a node type", typ)
		}
		for i, a := range args {
			if a == "tv" {
				var err error
				if tv, err = parseTV(args[i+1:]); err != nil {
					return nil, err
				}
				args = args[:i]
				break
			}
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("link needs at least one target")
		}
		out := make([]uint64, len(args))
		for i, a := range args {
			id, err := strconv.ParseUint(a, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("bad atom id %q", a)
			}
			if _, ok := g.GetAtom(id); !ok {
				return nil, fmt.Errorf("atom %d does not exist", id)
			}
			out[i] = id
		}
		return g.AddLink(typ, out, tv), nil
	}
	return nil, fmt.Errorf("unknown command %q", f[0])
}
